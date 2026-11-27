package transport

import (
	"net/netip"
	"testing"

	"github.com/pion/webrtc/v4"
)

func addrPort(port uint16) netip.AddrPort {
	return netip.AddrPortFrom(netip.MustParseAddr("203.0.113.9"), port)
}

func portPtr(value uint16) *uint16 { return &value }

func TestPredictedPortsStayInRangeAndNearestFirst(t *testing.T) {
	ports := predictedPorts(40000)
	if len(ports) == 0 {
		t.Fatal("没有生成预测端口")
	}
	if ports[0] != 40001 || ports[1] != 39999 {
		t.Fatalf("预测顺序不是最近优先：%v", ports[:2])
	}
	seen := map[int]bool{}
	for _, port := range ports {
		if port < 1 || port > 65535 {
			t.Fatalf("越界端口 %d", port)
		}
		if seen[port] {
			t.Fatalf("重复端口 %d", port)
		}
		seen[port] = true
		if port == 40000 {
			t.Fatal("不应包含已观测端口本身")
		}
	}
	// 边界附近必须被裁掉，不能回绕成 65535。
	for _, port := range predictedPorts(3) {
		if port < 1 || port > 65535 {
			t.Fatalf("边界未裁剪：%d", port)
		}
	}
	// 稀疏环必须真的伸到远处，否则对称 NAT 的端口块覆盖不到。
	farthest := 0
	for _, port := range ports {
		delta := port - 40000
		if delta < 0 {
			delta = -delta
		}
		if delta > farthest {
			farthest = delta
		}
	}
	if farthest < 256 {
		t.Fatalf("预测范围只到 ±%d，覆盖不了运营商端口块", farthest)
	}
	if got := predictedPorts(0); got != nil {
		t.Fatalf("无效端口不应产生预测：%v", got)
	}
}

func TestPredictCandidatesOnlyExpandsMappedUDP(t *testing.T) {
	mid := "0"
	ufrag := "abcd"
	srflx := webrtc.ICECandidateInit{
		Candidate:        "candidate:1 1 udp 1694498815 203.0.113.9 40000 typ srflx raddr 10.0.0.2 rport 40000 ufrag abcd",
		SDPMid:           &mid,
		SDPMLineIndex:    portPtr(0),
		UsernameFragment: &ufrag,
	}
	out := predictCandidates(srflx)
	if len(out) != len(predictedPorts(40000)) {
		t.Fatalf("预测数量不一致：%d", len(out))
	}
	addr, port, gotUfrag, ok := predictableCandidate(out[0].Candidate)
	if !ok || addr != "203.0.113.9" || port != 40001 || gotUfrag != "abcd" {
		t.Fatalf("预测候选格式错误：%s", out[0].Candidate)
	}
	if out[0].UsernameFragment == nil || *out[0].UsernameFragment != "abcd" {
		t.Fatal("预测候选缺少 ufrag，会被代次队列丢弃")
	}

	for _, rejected := range []string{
		"candidate:1 1 udp 1 203.0.113.9 40000 typ host",
		"candidate:1 1 udp 1 203.0.113.9 40000 typ relay raddr 10.0.0.2 rport 40000",
		"candidate:1 1 tcp 1 203.0.113.9 40000 typ srflx raddr 10.0.0.2 rport 40000",
	} {
		if got := predictCandidates(webrtc.ICECandidateInit{Candidate: rejected}); got != nil {
			t.Fatalf("不应预测 %q", rejected)
		}
	}
}

func TestNATReportVerdict(t *testing.T) {
	stable := NATReport{Mappings: []NATObservation{
		{Mapped: addrPort(4719)},
		{Mapped: addrPort(4719)},
	}}
	if got := stable.Verdict(); got != "映射与目的地无关（锥形 NAT），对端主动发包可以打通" {
		t.Fatalf("锥形判定错误：%s", got)
	}
	symmetric := NATReport{Mappings: []NATObservation{
		{Mapped: addrPort(4719)},
		{Mapped: addrPort(5720)},
	}}
	if got := symmetric.Verdict(); got != "映射随目的地变化（对称 NAT），只能靠端口预测或中继" {
		t.Fatalf("对称判定错误：%s", got)
	}
	dead := NATReport{Mappings: []NATObservation{{Error: "无响应"}}}
	if dead.Verdict() != "所有 STUN 无响应：UDP 可能被当前网络阻断，直连无法建立" {
		t.Fatalf("无响应判定错误：%s", dead.Verdict())
	}
}

func TestNATMapperNilIsSafe(t *testing.T) {
	var m *NATMapper
	if m.Available() || m.Method() != "" || m.Mappings() != nil {
		t.Fatal("空映射器不应报告可用")
	}
	if err := m.Close(); err != nil {
		t.Fatalf("空映射器关闭失败：%v", err)
	}
	if _, err := m.Map(t.Context(), "udp", addrPort(1), 1, 0); err == nil {
		t.Fatal("空映射器不应建立映射")
	}
}
