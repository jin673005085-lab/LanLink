package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const DefaultSignalURL = "https://lanlink.example.com"

var httpClient = &http.Client{
	Timeout: 15 * time.Second,
	// 凭证不随重定向发送到其他域名。
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// SignalClient scopes an optional loopback HTTP proxy to Worker requests and WebSockets.
type SignalClient struct{ client *http.Client }

func NewSignalClient(proxyPort int) (*SignalClient, error) {
	if proxyPort < 0 || proxyPort > 65535 {
		return nil, fmt.Errorf("本地代理端口必须为 1–65535，留空可关闭")
	}
	if proxyPort == 0 {
		return nil, nil
	}
	proxy := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(proxyPort))}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(proxy)
	tr.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
		if res.StatusCode != http.StatusOK {
			return &responseStatusError{status: res.StatusCode, detail: "本地代理 CONNECT"}
		}
		return nil
	}
	client := *httpClient
	client.Transport = tr
	return &SignalClient{client: &client}, nil
}

func (c *SignalClient) http() *http.Client {
	if c == nil {
		return httpClient
	}
	return c.client
}

func signalBase(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("信令地址必须是完整域名根地址，例如 https://lanlink.example.com")
	}
	if u.Scheme != "https" {
		if u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1") {
			return nil, fmt.Errorf("公网信令必须使用 HTTPS；HTTP 仅允许本机开发")
		}
	}
	u.Path = ""
	return u, nil
}

func (c *SignalClient) requestJSON(ctx context.Context, method, endpoint, token string, body any, out any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, payload)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-LanLink-Version", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return c.connectionError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024+1))
	if err != nil {
		return fmt.Errorf("读取信令响应失败：%w", err)
	}
	if len(data) > 64*1024 {
		return fmt.Errorf("信令响应超过大小限制")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseError(resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("信令响应格式无效：%w", err)
	}
	return nil
}

func (c *SignalClient) connectionError(err error) error {
	if c != nil {
		return fmt.Errorf("无法通过本地代理连接信令，请检查代理是否运行及端口是否正确：%w", err)
	}
	return fmt.Errorf("无法连接信令服务，请检查域名与网络：%w", err)
}

type Identity struct {
	PublicIP *string `json:"ip"`
	Country  *string `json:"country"`
	Org      *string `json:"asOrganization"`
}

func WhoAmI(ctx context.Context, signalURL string) (Identity, error) {
	return (*SignalClient)(nil).WhoAmI(ctx, signalURL)
}

func (c *SignalClient) WhoAmI(ctx context.Context, signalURL string) (Identity, error) {
	u, err := signalBase(signalURL)
	if err != nil {
		return Identity{}, err
	}
	var result Identity
	if err := c.requestJSON(ctx, http.MethodGet, u.String()+"/whoami", "", nil, &result); err != nil {
		return Identity{}, err
	}
	return result, nil
}

type responseStatusError struct {
	status int
	detail string
}

func (e *responseStatusError) Error() string {
	return fmt.Sprintf("信令服务拒绝请求（%d）：%s", e.status, e.detail)
}

func responseError(status int, data []byte) error {
	var apiError struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(data, &apiError)
	detail := apiError.Message
	if detail == "" {
		detail = apiError.Error
	}
	if detail == "" {
		detail = http.StatusText(status)
	}
	return &responseStatusError{status: status, detail: detail}
}

func CreateRoom(ctx context.Context, signalURL string) (room, hostToken string, err error) {
	return (*SignalClient)(nil).CreateRoom(ctx, signalURL)
}

func (c *SignalClient) CreateRoom(ctx context.Context, signalURL string) (room, hostToken string, err error) {
	u, err := signalBase(signalURL)
	if err != nil {
		return "", "", err
	}
	var result struct {
		Version   int    `json:"v"`
		Room      string `json:"room"`
		HostToken string `json:"hostToken"`
	}
	err = signalAttempt(ctx, "创建房间", 15*time.Second, func(attempt context.Context) error {
		return c.requestJSON(attempt, http.MethodPost, u.String()+"/rooms", "", nil, &result)
	})
	if err != nil {
		return "", "", err
	}
	if result.Version != protocolVersion || !validRoom(result.Room) || len(result.HostToken) < 32 {
		return "", "", fmt.Errorf("服务端返回的房间或房主凭证无效")
	}
	return result.Room, result.HostToken, nil
}

func validRoom(code string) bool {
	if len(code) != 6 {
		return false
	}
	return strings.IndexFunc(code, func(r rune) bool { return r < '0' || r > '9' }) == -1
}

type signalStageKey struct{}
type signalFailure struct {
	op, stage string
	number    int
	elapsed   time.Duration
	err       error
}

func (e *signalFailure) Error() string { return fmt.Sprintf("%s：%v", DiagnosticCause(e), e.err) }
func (e *signalFailure) Unwrap() error { return e.err }

func signalAttempt(parent context.Context, op string, budget time.Duration, call func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	for number := 1; ; number++ {
		var stage atomic.Value
		stage.Store("连接信令或代理")
		var connected atomic.Bool
		trace := &httptrace.ClientTrace{
			DNSStart:     func(httptrace.DNSStartInfo) { stage.Store("DNS") },
			ConnectStart: func(string, string) { stage.Store("TCP 连接") },
			ConnectDone: func(_, _ string, err error) {
				if err == nil {
					stage.Store("TCP 已通，等待代理 CONNECT 或 TLS")
				}
			},
			TLSHandshakeStart:    func() { stage.Store("TLS 握手") },
			GotConn:              func(httptrace.GotConnInfo) { connected.Store(true); stage.Store("发送 HTTP 请求") },
			WroteRequest:         func(httptrace.WroteRequestInfo) { stage.Store("等待 HTTP 响应") },
			GotFirstResponseByte: func() { stage.Store("读取 HTTP 响应") },
		}
		started := time.Now()
		err := call(httptrace.WithClientTrace(context.WithValue(ctx, signalStageKey{}, &stage), trace))
		if err == nil {
			return nil
		}
		failure := &signalFailure{op, stage.Load().(string), number, time.Since(started), err}
		// A room may already exist once HTTP obtains a connection. Do not repeat an ambiguous POST/join.
		var status *responseStatusError
		var cert *tls.CertificateVerificationError
		if number == 2 || connected.Load() || ctx.Err() != nil || (errors.As(err, &status) && status.status != 502 && status.status != 503 && status.status != 504) || errors.As(err, &cert) {
			return failure
		}
		timer := time.NewTimer(350 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
