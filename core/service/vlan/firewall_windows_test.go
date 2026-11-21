//go:build windows

package vlan

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestFirewallRuleScope(t *testing.T) {
	var script string
	if err := configureFirewall(42, netip.MustParseAddr("10.26.7.9"), func(s string) error { script = s; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Get-NetAdapter -InterfaceIndex 42", "InterfaceAlias=$adapter.Name", "RemoteAddress='10.26.7.0/24'",
		"-Name 'LanLink-VLAN-Inbound'", "-Direction Inbound", "-Name 'LanLink-VLAN-Outbound'", "-Direction Outbound",
		"$common.RemoteAddress = @($common.RemoteAddress, '224.0.0.0/4', '255.255.255.255')", "$rule.Description -cne $marker", "Remove-NetFirewallRule", "PolicyStore='PersistentStore'",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(script, "LocalAddress=") || strings.Index(script, "Remove-NetFirewallRule") > strings.Index(script, "New-NetFirewallRule") {
		t.Fatal("rule must allow group destinations and remove old rules before adding replacements")
	}
}

func TestFirewallErrors(t *testing.T) {
	failure := errors.New("test failure")
	called := false
	run := func(string) error { called = true; return failure }
	if err := configureFirewall(42, netip.IPv6Loopback(), run); err == nil || called {
		t.Fatalf("invalid IP: error=%v, called=%v", err, called)
	}
	if err := configureFirewall(42, netip.MustParseAddr("10.26.8.1"), run); !errors.Is(err, failure) {
		t.Fatalf("configure error: %v", err)
	}
	if err := clearFirewall(run); !errors.Is(err, failure) {
		t.Fatalf("cleanup error: %v", err)
	}
}
