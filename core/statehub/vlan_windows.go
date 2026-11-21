package statehub

import (
	"fmt"
	"lanlink/core/service/vlan"
	"lanlink/core/transport"
	"slices"
)

func checkVLANAdministrator() error         { return vlan.CheckAdministrator() }
func vlanLocalExclusions() ([]uint8, error) { return vlan.LocalExclusions() }
func newVLAN(log func(string, ...any)) (vlanService, error) {
	svc, err := vlan.New(log)
	if err != nil {
		if svc != nil {
			svc.Close()
		}
		return nil, err
	}
	return svc, nil
}

func (h *StateHub) DiagnoseVLAN() vlan.Diagnosis {
	h.mu.Lock()
	ctx := h.ctx
	var room *transport.Room
	if h.session != nil {
		room, ctx = h.session.room, h.session.ctx
	}
	h.mu.Unlock()
	var state transport.VLANState
	if room != nil {
		state = room.VLANState()
	}
	result := vlan.Diagnose(ctx, state)
	h.record(true, "联机诊断", fmt.Sprintf("网卡检查　存在 %t，房间路由 %t，MC 组播路由 %t，网络类别 %s", result.Exists, slices.Contains(result.Routes, state.Subnet.String()), slices.Contains(result.Routes, "224.0.2.60/32"), result.Firewall))
	for _, member := range result.Members {
		outcome := "未取得测量结果"
		if member.Loss != nil {
			outcome = fmt.Sprintf("丢包 %.0f%%", *member.Loss)
		}
		if member.RTTMS != nil {
			outcome += fmt.Sprintf("，RTT %.1f ms", *member.RTTMS)
		}
		h.record(true, "联机诊断", fmt.Sprintf("成员 %s 虚拟 IP Ping　%s", transport.PeerTag(member.ID), outcome))
	}
	return result
}
