package vlan

import (
	"context"
	"net/netip"
	"testing"
)

func TestSourceBoundPing(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")
	var result MemberPing
	pingMember(context.Background(), loopback, loopback, &result)
	if result.Error != "" || result.RTTMS == nil || result.Loss == nil || *result.Loss != 0 {
		t.Fatalf("IPv4 源地址绑定 Ping 失败：%+v", result)
	}
}
