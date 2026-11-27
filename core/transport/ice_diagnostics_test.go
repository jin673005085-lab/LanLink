package transport

import (
	"strings"
	"testing"

	"github.com/pion/webrtc/v4"
)

func TestICESummaryHasPathEvidenceWithoutAddresses(t *testing.T) {
	stats := webrtc.StatsReport{
		"a": webrtc.ICECandidateStats{Type: webrtc.StatsTypeLocalCandidate, CandidateType: webrtc.ICECandidateTypeRelay, IP: "192.0.2.4", RelayProtocol: "tls"},
		"b": webrtc.ICECandidateStats{Type: webrtc.StatsTypeRemoteCandidate, CandidateType: webrtc.ICECandidateTypeHost, IP: "2001:db8::1"},
		"c": webrtc.ICECandidateStats{Type: webrtc.StatsTypeLocalCandidate, CandidateType: webrtc.ICECandidateTypeRelay, IP: "192.0.2.5", RelayProtocol: "tls"},
		"d": webrtc.ICECandidatePairStats{State: webrtc.StatsICECandidatePairStateSucceeded},
		"e": webrtc.ICECandidatePairStats{State: webrtc.StatsICECandidatePairStateInProgress},
	}
	if got := summarizeICE(stats, true); got != "本端 [relay/IPv4/tls×2]，对端 [host/IPv6×1]，候选对 1/2 通过，已选定；waiting 0、in-progress 1、failed 0、succeeded 1；STUN RequestsSent=0 ResponsesReceived=0 RequestsReceived=0 ResponsesSent=0" {
		t.Fatalf("连接诊断摘要不符：%s", got)
	}
	if got := summarizeICE(nil, false); got != "本端 [无]，对端 [无]，候选对 0/0 通过，未选定；waiting 0、in-progress 0、failed 0、succeeded 0；STUN RequestsSent=0 ResponsesReceived=0 RequestsReceived=0 ResponsesSent=0" {
		t.Fatalf("空 ICE 摘要不符：%s", got)
	}
}

func TestUnansweredChecksAndExportPrivacy(t *testing.T) {
	got := summarizeICE(webrtc.StatsReport{"pair": webrtc.ICECandidatePairStats{State: webrtc.StatsICECandidatePairStateFailed, RequestsSent: 9}}, false)
	if !strings.Contains(got, "failed 1") || !strings.Contains(got, "RequestsSent=9 ResponsesReceived=0 RequestsReceived=0 ResponsesSent=0；本端已发出检查，对端既没有请求进来也没有响应") ||
		!strings.Contains(got, "路由器 UPnP 映射") || !strings.Contains(got, "全部候选对已失败") {
		t.Fatal(got)
	}
	got = summarizeICE(webrtc.StatsReport{
		"one": webrtc.ICECandidatePairStats{RequestsSent: 9, RequestsReceived: 4, ResponsesSent: 4},
		"two": webrtc.ICECandidatePairStats{RequestsSent: 3, RequestsReceived: 2, ResponsesSent: 2},
	}, false)
	if !strings.Contains(got, "RequestsSent=12 ResponsesReceived=0 RequestsReceived=6 ResponsesSent=6；已收到对端的检查请求") {
		t.Fatal(got)
	}
	raw := "dial 203.0.113.55:443 [2001:db8::123]:443 ::ffff:203.0.113.56 failed:203.0.113.57:42820 peer:[2001:db8::42]:42820 local 192.168.2.1"
	redacted := RedactPublicIPs(raw)
	if strings.Contains(redacted, "203.0.113") || strings.Contains(redacted, "2001:db8") || !strings.Contains(redacted, "192.168.2.1") {
		t.Fatal(redacted)
	}
}

func TestPeerMappingShape(t *testing.T) {
	cone := map[string]map[int]bool{"203.0.113.5": {40000: true}}
	if got := peerMappingShape(cone); got != "每个公网 IP 只有一个端口（对端映射与目的地无关）" {
		t.Fatal(got)
	}
	symmetric := map[string]map[int]bool{"203.0.113.5": {40000: true, 40123: true}}
	if got := peerMappingShape(symmetric); got != "同一公网 IP 有 2 个端口（对端为对称 NAT）" {
		t.Fatal(got)
	}
	private := map[string]map[int]bool{"192.168.1.9": {25565: true}}
	if got := peerMappingShape(private); got != "只有内网地址（对端未拿到公网映射）" {
		t.Fatal(got)
	}
	if got := peerMappingShape(nil); got != "未收到" {
		t.Fatal(got)
	}
}
