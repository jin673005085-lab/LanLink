package transport

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

// Only mark format strings whose arguments are safe to share with a room member.
const DiagnosticPrefix = "联机诊断 · "

func PeerTag(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%x", sum[:4])
}

func orNone(values []string) string {
	if len(values) == 0 {
		return "无"
	}
	return strings.Join(values, "、")
}

// isPrivateEndpoint reports whether an ICE address is inside a private network.
// A selected pair with such a remote end means both sides share one routed
// intranet and no NAT traversal took place.
func isPrivateEndpoint(address string) bool {
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	return addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast()
}

// peerMappingShape turns the peer's advertised endpoints into a verdict. One
// public IP with several ports means the peer maps per destination, which is
// the case that cannot be punched from this side.
func peerMappingShape(mapped map[string]map[int]bool) string {
	if len(mapped) == 0 {
		return "未收到"
	}
	public := 0
	for ip, ports := range mapped {
		if parsed, err := netip.ParseAddr(ip); err != nil || parsed.IsPrivate() || parsed.IsLoopback() {
			continue
		}
		public++
		if len(ports) > 1 {
			return "同一公网 IP 有 " + strconv.Itoa(len(ports)) + " 个端口（对端为对称 NAT）"
		}
	}
	if public == 0 {
		return "只有内网地址（对端未拿到公网映射）"
	}
	return "每个公网 IP 只有一个端口（对端映射与目的地无关）"
}

// DiagnosticCause keeps URLs, server response text and local paths out of shared reports.
func DiagnosticCause(err error) string {
	var attempt *signalFailure
	var sys *os.SyscallError
	var status *responseStatusError
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var timeout net.Error
	switch {
	case errors.As(err, &attempt):
		return fmt.Sprintf("%s · %s · 第 %d 次，耗时 %s · %s", attempt.op, attempt.stage, attempt.number, attempt.elapsed.Round(time.Millisecond), DiagnosticCause(attempt.err))
	case errors.As(err, &status):
		return fmt.Sprintf("HTTP %d", status.status)
	case errors.Is(err, context.Canceled):
		return "已取消"
	case errors.As(err, &cert):
		return "TLS 证书校验失败"
	case errors.As(err, &dns):
		if dns.IsTimeout {
			return "DNS 查询超时"
		}
		return "DNS 查询失败"
	case errors.Is(err, os.ErrPermission):
		return "权限不足"
	case errors.Is(err, syscall.EADDRINUSE):
		return "本机端口已被占用"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "连接被拒绝"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected EOF"
	case errors.Is(err, io.EOF):
		return "EOF"
	case errors.Is(err, syscall.ECONNRESET):
		return "连接被重置 (ECONNRESET)"
	case errors.As(err, &sys):
		var errno syscall.Errno
		if errors.As(sys.Err, &errno) {
			return fmt.Sprintf("系统网络错误 %d (%s)", uintptr(errno), errno.Error())
		}
		return "系统网络错误"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "连接超时"
	default:
		return fmt.Sprintf("错误类型 %T（原始详情见本机记录）", err)
	}
}

func iceCandidateKind(c webrtc.ICECandidateStats) string {
	family := "未知地址族"
	if ip, err := netip.ParseAddr(c.IP); err == nil {
		family = "IPv6"
		if ip.Unmap().Is4() {
			family = "IPv4"
		}
	}
	kind := c.CandidateType.String() + "/" + family
	if c.CandidateType == webrtc.ICECandidateTypeRelay && c.Type == webrtc.StatsTypeLocalCandidate {
		switch c.RelayProtocol {
		case "udp", "tcp", "tls":
			kind += "/" + c.RelayProtocol
		}
	}
	return kind
}

func summarizeICE(stats webrtc.StatsReport, selected bool) string {
	local, remote := map[string]int{}, map[string]int{}
	pairs, succeeded := 0, 0
	states := map[webrtc.StatsICECandidatePairState]int{}
	var requestsSent, responsesReceived, requestsReceived, responsesSent uint64
	for _, stat := range stats {
		switch s := stat.(type) {
		case webrtc.ICECandidateStats:
			if s.Type == webrtc.StatsTypeLocalCandidate {
				local[iceCandidateKind(s)]++
			} else if s.Type == webrtc.StatsTypeRemoteCandidate {
				remote[iceCandidateKind(s)]++
			}
		case webrtc.ICECandidatePairStats:
			pairs++
			states[s.State]++
			requestsSent += s.RequestsSent
			responsesReceived += s.ResponsesReceived
			requestsReceived += s.RequestsReceived
			responsesSent += s.ResponsesSent
			if s.State == webrtc.StatsICECandidatePairStateSucceeded {
				succeeded++
			}
		}
	}
	format := func(counts map[string]int) string {
		if len(counts) == 0 {
			return "无"
		}
		entries := make([]string, 0, len(counts))
		for kind, count := range counts {
			entries = append(entries, fmt.Sprintf("%s×%d", kind, count))
		}
		slices.Sort(entries)
		return strings.Join(entries, "、")
	}
	selection := "未选定"
	if selected {
		selection = "已选定"
	}
	result := fmt.Sprintf("本端 [%s]，对端 [%s]，候选对 %d/%d 通过，%s；waiting %d、in-progress %d、failed %d、succeeded %d；STUN RequestsSent=%d ResponsesReceived=%d RequestsReceived=%d ResponsesSent=%d", format(local), format(remote), succeeded, pairs, selection, states[webrtc.StatsICECandidatePairStateWaiting], states[webrtc.StatsICECandidatePairStateInProgress], states[webrtc.StatsICECandidatePairStateFailed], succeeded, requestsSent, responsesReceived, requestsReceived, responsesSent)
	if requestsSent > 0 && responsesReceived == 0 {
		if requestsReceived > 0 {
			result += "；已收到对端的检查请求，本端发出的检查仍在等待有效响应"
		} else {
			result += "；本端已发出检查，对端既没有请求进来也没有响应：两端被各自的 NAT 过滤分别挡住"
			result += "。需要至少一端能被主动打入（路由器 UPnP 映射、公网 IPv4，或改用 IPv6）"
		}
	}
	if pairs > 0 && states[webrtc.StatsICECandidatePairStateFailed] == pairs {
		result += "；全部候选对已失败"
	}
	return result
}

func (r *Room) logSlowICE(p *peer) {
	// Pion clears its candidates and checklist before reporting ICE failure.
	for _, delay := range []time.Duration{5 * time.Second, 15 * time.Second} {
		timer := time.NewTimer(delay)
		select {
		case <-r.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if p.pc.ConnectionState() != webrtc.PeerConnectionStateConnecting {
			return
		}
		dtls := p.pc.SCTP().Transport()
		stats := p.pc.GetStats()
		_, selected := dtls.ICETransport().GetSelectedCandidatePairStats()
		p.mu.Lock()
		mapped := make([]string, 0, len(p.mapped)+1)
		if r.network != nil && r.network.gatewayUDP.IsValid() && !r.network.gatewayUDP.Addr().IsUnspecified() {
			mapped = append(mapped, "网关 "+r.network.gatewayUDP.String())
		}
		for i, c := range p.mapped {
			wire, err := ice.UnmarshalCandidate(strings.TrimPrefix(c.Candidate, "candidate:"))
			if err == nil {
				mapped = append(mapped, wire.Address()+":"+strconv.Itoa(wire.Port()))
				stats[fmt.Sprintf("mapped-%d", i)] = webrtc.ICECandidateStats{Type: webrtc.StatsTypeLocalCandidate, CandidateType: webrtc.ICECandidateTypeSrflx, IP: wire.Address()}
			}
		}
		generation := fmt.Sprintf("代次 本端 %s/对端 %s，trickle 已应用 %d、待 SDP %d、旧代丢弃 %d；本端映射 %s；端口预测 %d 个；对端映射 %s",
			PeerTag(p.localFrag), PeerTag(p.incoming.current), p.incoming.applied, len(p.incoming.pending), p.incoming.stale,
			orNone(mapped), p.predictedCount, peerMappingShape(p.remoteMapped))
		p.mu.Unlock()
		if p.pc.ConnectionState() == webrtc.PeerConnectionStateConnecting {
			r.cfg.Log(DiagnosticPrefix+"成员 %s 建链诊断：ICE %s，DTLS %s，%s", PeerTag(p.info.ID), p.pc.ICEConnectionState(), dtls.State(), summarizeICE(stats, selected)+"；"+generation)
		}
	}
}

var addressToken = regexp.MustCompile(`[0-9A-Fa-f:.]+`)
var dottedAddress = regexp.MustCompile(`(?:[0-9]{1,3}\.){3}[0-9]{1,3}`)

func publicAddress(text string) bool {
	ip, err := netip.ParseAddr(text)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// Error messages may contain endpoints with a port, brackets, or an adjacent label.
func RedactPublicIPs(text string) string {
	return addressToken.ReplaceAllStringFunc(text, func(token string) string {
		raw := strings.TrimRight(token, ".")
		for offset := 0; offset < len(raw); {
			if publicAddress(raw[offset:]) {
				return token[:offset] + "[IP]" + token[len(raw):]
			}
			next := strings.IndexByte(raw[offset:], ':')
			if next < 0 {
				break
			}
			offset += next + 1
		}
		return dottedAddress.ReplaceAllStringFunc(token, func(ip string) string {
			if publicAddress(ip) {
				return "[IP]"
			}
			return ip
		})
	})
}
