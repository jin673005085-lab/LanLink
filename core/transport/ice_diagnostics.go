package transport

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pion/webrtc/v4"
)

// Only mark format strings whose arguments are safe to share with a room member.
const DiagnosticPrefix = "联机诊断 · "

func PeerTag(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%x", sum[:4])
}

// DiagnosticCause keeps URLs, server response text and local paths out of shared reports.
func DiagnosticCause(err error) string {
	var status *responseStatusError
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var timeout net.Error
	switch {
	case errors.As(err, &status):
		return fmt.Sprintf("HTTP %d", status.status)
	case errors.Is(err, context.Canceled):
		return "已取消"
	case errors.As(err, &cert):
		return "TLS 证书校验失败"
	case errors.As(err, &dns):
		return "DNS 查询失败"
	case errors.Is(err, os.ErrPermission):
		return "权限不足"
	case errors.Is(err, syscall.EADDRINUSE):
		return "本机端口已被占用"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "连接被拒绝"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "连接超时"
	default:
		return "失败，请在本机记录中查看原始错误"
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
	return fmt.Sprintf("本端 [%s]，对端 [%s]，候选对 %d/%d 通过，%s", format(local), format(remote), succeeded, pairs, selection)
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
		if p.pc.ConnectionState() == webrtc.PeerConnectionStateConnecting {
			r.cfg.Log(DiagnosticPrefix+"成员 %s 建链诊断：ICE %s，DTLS %s，%s", PeerTag(p.info.ID), p.pc.ICEConnectionState(), dtls.State(), summarizeICE(stats, selected))
		}
	}
}
