package transport

import (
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
	if got := summarizeICE(stats, true); got != "本端 [relay/IPv4/tls×2]，对端 [host/IPv6×1]，候选对 1/2 通过，已选定" {
		t.Fatalf("连接诊断摘要不符：%s", got)
	}
	if got := summarizeICE(nil, false); got != "本端 [无]，对端 [无]，候选对 0/0 通过，未选定" {
		t.Fatalf("空 ICE 摘要不符：%s", got)
	}
}
