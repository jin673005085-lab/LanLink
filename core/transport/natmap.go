package transport

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

// A router that forwards a fixed UDP or TCP port removes the last unknown in
// cross-network play: the peer no longer has to guess whether the home NAT
// accepts an unsolicited packet. UPnP-IGD is widespread on consumer routers,
// NAT-PMP is the fallback on Apple and some OpenWrt builds.

const (
	ssdpHost        = "239.255.255.250"
	ssdpPort        = 1900
	natPMPPort      = 5351
	upnpAliveRenew  = 10 * time.Minute
	upnpRequestTime = 4 * time.Second
)

// NATMapping is one externally reachable endpoint created on the gateway.
type NATMapping struct {
	Method   string // "UPnP-IGD" 或 "NAT-PMP"
	Proto    string // "udp" 或 "tcp"
	External netip.AddrPort
	Internal netip.AddrPort
	Lease    time.Duration
}

func (m NATMapping) String() string {
	return fmt.Sprintf("%s %s %s → %s", m.Method, strings.ToUpper(m.Proto), m.External, m.Internal)
}

// NATMapper owns the mappings it created and renews them until Close.
type NATMapper struct {
	mu       sync.Mutex
	gateway  *upnpGateway
	local    netip.Addr
	mappings []NATMapping
	cancel   context.CancelFunc
	done     chan struct{}
	closed   bool
	log      func(string, ...any)
}

func (m *NATMapper) Log(format string, args ...any) {
	if m.log != nil {
		m.log(format, args...)
	}
}

// NewNATMapper discovers the gateway once. A failure is not fatal: the room
// continues with STUN-only punching.
func NewNATMapper(ctx context.Context, local netip.Addr, log func(string, ...any)) *NATMapper {
	m := &NATMapper{local: local, done: make(chan struct{}), log: log}
	m.gateway = discoverUPnP(ctx, local, log)
	if m.gateway == nil {
		m.Log(DiagnosticPrefix + "未发现可用的 UPnP/NAT-PMP 网关，继续使用 STUN 打洞")
	}
	return m
}

// Map asks the gateway to forward proto/internal and returns the public endpoint.
func (m *NATMapper) Map(ctx context.Context, proto string, internal netip.AddrPort, externalPort int, lease time.Duration) (*NATMapping, error) {
	if m == nil || m.gateway == nil {
		return nil, errors.New("网关不支持自动端口映射")
	}
	if lease <= 0 {
		lease = upnpAliveRenew + 5*time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, upnpRequestTime*2)
	defer cancel()
	port, err := m.gateway.addPortMapping(ctx, proto, internal, externalPort, lease)
	if err != nil {
		return nil, err
	}
	mapping := NATMapping{
		Method:   m.gateway.method,
		Proto:    strings.ToLower(proto),
		Internal: internal,
		Lease:    lease,
	}
	if !m.gateway.behindNAT && m.gateway.external.IsValid() {
		mapping.External = netip.AddrPortFrom(m.gateway.external, uint16(port))
	} else {
		// 双层 NAT：外部地址由 STUN 决定，这里只保证第一层网关已经放行。
		mapping.External = netip.AddrPortFrom(netip.IPv4Unspecified(), uint16(port))
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = m.gateway.deletePortMapping(context.Background(), proto, port)
		return nil, errors.New("端口映射管理器已关闭")
	}
	m.mappings = append(m.mappings, mapping)
	if m.cancel == nil {
		renewCtx, renewCancel := context.WithCancel(context.Background())
		m.cancel = renewCancel
		go m.renewLoop(renewCtx)
	}
	m.mu.Unlock()
	m.Log(DiagnosticPrefix+"已建立端口映射：%s，租约 %s", mapping, lease)
	return &mapping, nil
}

func (m *NATMapper) renewLoop(ctx context.Context) {
	defer close(m.done)
	ticker := time.NewTicker(upnpAliveRenew)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		m.mu.Lock()
		items := append([]NATMapping(nil), m.mappings...)
		m.mu.Unlock()
		for _, item := range items {
			callCtx, cancel := context.WithTimeout(context.Background(), upnpRequestTime)
			_, err := m.gateway.addPortMapping(callCtx, item.Proto, item.Internal, int(item.External.Port()), item.Lease)
			cancel()
			if err != nil {
				m.Log(DiagnosticPrefix+"端口映射续期失败：%v", err)
			}
		}
	}
}

// Close removes the mappings it created so a stale forward cannot outlive the
// session on the router.
func (m *NATMapper) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	items := m.mappings
	m.mappings = nil
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		<-m.done
	}
	var firstErr error
	for _, item := range items {
		ctx, stop := context.WithTimeout(context.Background(), upnpRequestTime)
		err := m.gateway.deletePortMapping(ctx, item.Proto, int(item.External.Port()))
		stop()
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Mappings returns a copy of the active mappings.
func (m *NATMapper) Mappings() []NATMapping {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]NATMapping(nil), m.mappings...)
}

// Available reports whether a gateway accepted the discovery handshake.
func (m *NATMapper) Available() bool {
	return m != nil && m.gateway != nil
}

// Method names the mapping protocol in use, for logs and diagnostics.
func (m *NATMapper) Method() string {
	if !m.Available() {
		return ""
	}
	return m.gateway.method
}

// PublicIPv4 is the WAN address reported by the gateway, when it exposes one.
func (m *NATMapper) PublicIPv4() netip.Addr {
	if m == nil || m.gateway == nil {
		return netip.Addr{}
	}
	return m.gateway.external
}

type upnpGateway struct {
	method     string
	service    string
	controlURL *url.URL
	external   netip.Addr
	local      netip.Addr
	// behindNAT means the gateway's own WAN address is private, so the real
	// public endpoint has to come from STUN instead of the gateway.
	behindNAT bool
}

func (g *upnpGateway) addPortMapping(ctx context.Context, proto string, internal netip.AddrPort, externalPort int, lease time.Duration) (int, error) {
	if g.method == "NAT-PMP" {
		return natpmpMap(ctx, g.local, g.controlURL, proto, int(internal.Port()), externalPort, lease)
	}
	args := []string{
		"<NewRemoteHost></NewRemoteHost>",
		"<NewExternalPort>" + strconv.Itoa(externalPort) + "</NewExternalPort>",
		"<NewProtocol>" + strings.ToUpper(proto) + "</NewProtocol>",
		"<NewInternalPort>" + strconv.Itoa(int(internal.Port())) + "</NewInternalPort>",
		"<NewInternalClient>" + internal.Addr().String() + "</NewInternalClient>",
		"<NewEnabled>1</NewEnabled>",
		"<NewPortMappingDescription>LanLink 直连</NewPortMappingDescription>",
		"<NewLeaseDuration>" + strconv.Itoa(int(lease/time.Second)) + "</NewLeaseDuration>",
	}
	body, err := g.soap(ctx, "AddPortMapping", args...)
	if err != nil {
		return 0, err
	}
	_ = body
	if externalPort != 0 {
		return externalPort, nil
	}
	// A router may pick the port itself; read the mapping back is not portable,
	// so require the caller to retry a concrete port instead.
	return 0, errors.New("路由器未返回实际外部端口，请指定固定端口后重试")
}

func (g *upnpGateway) deletePortMapping(ctx context.Context, proto string, externalPort int) error {
	if g.method == "NAT-PMP" {
		return nil // NAT-PMP mappings expire with their lease.
	}
	_, err := g.soap(ctx, "DeletePortMapping",
		"<NewRemoteHost></NewRemoteHost>",
		"<NewExternalPort>"+strconv.Itoa(externalPort)+"</NewExternalPort>",
		"<NewProtocol>"+strings.ToUpper(proto)+"</NewProtocol>")
	return err
}

func (g *upnpGateway) soap(ctx context.Context, action string, args ...string) ([]byte, error) {
	envelope := `<?xml version="1.0" encoding="utf-8"?>` +
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">` +
		`<s:Body><u:` + action + ` xmlns:u="` + g.service + `">` + strings.Join(args, "") +
		`</u:` + action + `></s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.controlURL.String(), bytes.NewReader([]byte(envelope)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", `"`+g.service+`#`+action+`"`)
	resp, err := gatewayHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		if code, text := upnpError(body); code != "" {
			return nil, fmt.Errorf("路由器返回错误 %s：%s", code, text)
		}
		return nil, fmt.Errorf("路由器返回 HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func upnpError(body []byte) (string, string) {
	var doc struct {
		Code string `xml:"Body>Fault>detail>UPnPError>errorCode"`
		Text string `xml:"Body>Fault>detail>UPnPError>errorDescription"`
	}
	if xml.Unmarshal(body, &doc) != nil {
		return "", ""
	}
	return strings.TrimSpace(doc.Code), strings.TrimSpace(doc.Text)
}

// gatewayHTTPClient never uses an environment proxy: the control point lives on
// the local network and a proxy would silently swallow the request.
func gatewayHTTPClient() *http.Client {
	return &http.Client{
		Timeout: upnpRequestTime,
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
	}
}

func discoverUPnP(ctx context.Context, local netip.Addr, log func(string, ...any)) *upnpGateway {
	var fallback *upnpGateway
	for _, location := range ssdpLocations(ctx, local) {
		gw, err := fetchGatewayDescription(ctx, location, local)
		if err != nil {
			lg(log, "UPnP 描述读取失败：%v", err)
		}
		if gw == nil {
			continue
		}
		// A gateway that reports a real public WAN address is authoritative and
		// saves a STUN round trip; one behind another NAT is still useful for
		// opening the first hop, so keep it as the fallback.
		if !gw.behindNAT && gw.external.IsValid() {
			return gw
		}
		if fallback == nil {
			fallback = gw
		}
	}
	if fallback != nil {
		return fallback
	}
	return natpmpGateway(ctx, local, log)
}

func lg(log func(string, ...any), format string, args ...any) {
	if log != nil {
		log(format, args...)
	}
}

func ssdpLocations(ctx context.Context, local netip.Addr) []*url.URL {
	if !local.IsValid() {
		return nil
	}
	conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: local.AsSlice()}, &net.UDPAddr{IP: net.ParseIP(ssdpHost), Port: ssdpPort})
	if err != nil {
		return nil
	}
	defer conn.Close()
	_ = ipv4.NewPacketConn(conn).SetMulticastTTL(2)
	search := strings.Join([]string{
		"M-SEARCH * HTTP/1.1",
		"HOST: " + ssdpHost + ":" + strconv.Itoa(ssdpPort),
		`MAN: "ssdp:discover"`,
		"MX: 2",
		"ST: urn:schemas-upnp-org:device:InternetGatewayDevice:1",
		"", "",
	}, "\r\n")
	if _, err := conn.Write([]byte(search)); err != nil {
		return nil
	}
	deadline := time.Now().Add(1200 * time.Millisecond)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	seen := map[string]bool{}
	var out []*url.URL
	buf := make([]byte, 4096)
	for {
		_ = conn.SetReadDeadline(deadline)
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		for _, line := range strings.Split(string(buf[:n]), "\r\n") {
			if len(line) > 9 && strings.EqualFold(line[:9], "location:") {
				raw := strings.TrimSpace(line[9:])
				parsed, err := url.Parse(raw)
				if err != nil || parsed.Host == "" || seen[raw] {
					continue
				}
				seen[raw] = true
				out = append(out, parsed)
			}
		}
	}
	return out
}

type upnpDescription struct {
	URLBase string        `xml:"URLBase"`
	Device  upnpDeviceXML `xml:"device"`
}

type upnpDeviceXML struct {
	FriendlyName string `xml:"friendlyName"`
	DeviceType   string `xml:"deviceType"`
	DeviceList   struct {
		Devices []upnpDeviceXML `xml:"device"`
	} `xml:"deviceList"`
	ServiceList struct {
		Services []struct {
			ServiceType string `xml:"serviceType"`
			ControlURL  string `xml:"controlURL"`
		} `xml:"service"`
	} `xml:"serviceList"`
}

func (d upnpDeviceXML) walk(visit func(upnpDeviceXML) bool) bool {
	if visit(d) {
		return true
	}
	for _, child := range d.DeviceList.Devices {
		if child.walk(visit) {
			return true
		}
	}
	return false
}

func fetchGatewayDescription(ctx context.Context, location *url.URL, local netip.Addr) (*upnpGateway, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := gatewayHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("设备描述 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	var doc upnpDescription
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	base := location
	if doc.URLBase != "" {
		if parsed, err := url.Parse(strings.TrimSpace(doc.URLBase)); err == nil && parsed.Host != "" {
			base = parsed
		}
	}
	found := false
	control := ""
	service := ""
	doc.Device.walk(func(device upnpDeviceXML) bool {
		for _, svc := range device.ServiceList.Services {
			kind := svc.ServiceType
			if strings.Contains(kind, "WANIPConnection:1") || strings.Contains(kind, "WANPPPConnection:1") {
				ref, err := base.Parse(strings.TrimSpace(svc.ControlURL))
				if err != nil {
					continue
				}
				control, service, found = ref.String(), kind, true
				return true
			}
		}
		return false
	})
	if !found {
		return nil, nil
	}
	controlURL, err := url.Parse(control)
	if err != nil {
		return nil, err
	}
	gw := &upnpGateway{method: "UPnP-IGD", service: service, controlURL: controlURL, local: local, behindNAT: true}
	body, err := gw.soap(ctx, "GetExternalIPAddress")
	if err == nil {
		var doc struct {
			Value string `xml:"Body>GetExternalIPAddressResponse>NewExternalIPAddress"`
		}
		if xml.Unmarshal(body, &doc) == nil {
			if addr, err := netip.ParseAddr(strings.TrimSpace(doc.Value)); err == nil && addr.Is4() && addr.IsGlobalUnicast() {
				gw.external = addr
				gw.behindNAT = addr.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(addr)
			}
		}
	}
	return gw, nil
}

// natpmpGateway probes the usual gateway address with a NAT-PMP external
// address request. It is cheap and covers routers without SSDP.
func natpmpGateway(ctx context.Context, local netip.Addr, log func(string, ...any)) *upnpGateway {
	if !local.IsValid() || !local.Is4() {
		return nil
	}
	candidates := gatewayCandidates(local)
	for _, gw := range candidates {
		ip, err := natpmpExternalIPv4(ctx, local, gw)
		if err != nil || !ip.IsValid() {
			continue
		}
		behind := ip.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
		return &upnpGateway{method: "NAT-PMP", controlURL: &url.URL{Scheme: "natpmp", Host: gw.String()}, external: ip, local: local, behindNAT: behind}
	}
	_ = log
	return nil
}

func gatewayCandidates(local netip.Addr) []netip.Addr {
	out := []netip.Addr{}
	if !local.Is4() {
		return out
	}
	raw := local.As4()
	raw[3] = 1
	out = append(out, netip.AddrFrom4(raw))
	raw[3] = 254
	out = append(out, netip.AddrFrom4(raw))
	return out
}

func natpmpExternalIPv4(ctx context.Context, local, gateway netip.Addr) (netip.Addr, error) {
	conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: local.AsSlice()}, &net.UDPAddr{IP: gateway.AsSlice(), Port: natPMPPort})
	if err != nil {
		return netip.Addr{}, err
	}
	defer conn.Close()
	deadline := time.Now().Add(600 * time.Millisecond)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	if _, err := conn.Write([]byte{0, 0}); err != nil {
		return netip.Addr{}, err
	}
	buf := make([]byte, 32)
	n, err := conn.Read(buf)
	if err != nil {
		return netip.Addr{}, err
	}
	if n < 8 || buf[0] != 0 || buf[1] != 128 || binary.BigEndian.Uint16(buf[2:4]) != 0 {
		return netip.Addr{}, errors.New("NAT-PMP 响应无效")
	}
	var raw [4]byte
	copy(raw[:], buf[8:12])
	return netip.AddrFrom4(raw), nil
}

func natpmpMap(ctx context.Context, local netip.Addr, gateway *url.URL, proto string, internalPort, externalPort int, lease time.Duration) (int, error) {
	addr, err := netip.ParseAddr(gateway.Host)
	if err != nil {
		return 0, err
	}
	opcode := byte(1) // UDP
	if strings.EqualFold(proto, "tcp") {
		opcode = 2
	}
	conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: local.AsSlice()}, &net.UDPAddr{IP: addr.AsSlice(), Port: natPMPPort})
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	deadline := time.Now().Add(1200 * time.Millisecond)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	packet := make([]byte, 12)
	packet[1] = opcode
	binary.BigEndian.PutUint16(packet[4:6], uint16(internalPort))
	binary.BigEndian.PutUint16(packet[6:8], uint16(externalPort))
	binary.BigEndian.PutUint32(packet[8:12], uint32(lease/time.Second))
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := conn.Write(packet); err != nil {
			return 0, err
		}
		buf := make([]byte, 32)
		n, err := conn.Read(buf)
		if err != nil {
			continue
		}
		if n < 16 || buf[0] != 0 || buf[1] != 128+opcode {
			return 0, errors.New("NAT-PMP 映射响应无效")
		}
		code := binary.BigEndian.Uint16(buf[2:4])
		if code != 0 {
			return 0, fmt.Errorf("NAT-PMP 拒绝映射，错误码 %d", code)
		}
		return int(binary.BigEndian.Uint16(buf[10:12])), nil
	}
	return 0, errors.New("NAT-PMP 映射超时")
}
