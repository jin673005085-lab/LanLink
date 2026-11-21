//go:build windows

package vlan

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// Rules are persistent Windows Firewall rules, restricted to this interface and
// room. The adapter lock serializes replacement and stale-rule cleanup.
const firewallCleanup = `
$names = @('LanLink-VLAN-Inbound', 'LanLink-VLAN-Outbound')
$marker = 'LanLink VLAN room rule v1'
$failures = @()
foreach ($name in $names) {
    $rules = @(Get-NetFirewallRule -PolicyStore PersistentStore -Name $name -ErrorAction SilentlyContinue)
    foreach ($rule in $rules) {
        if ($rule.Description -cne $marker) {
            $failures += "防火墙规则名称已被占用: $name"
            continue
        }
        try { $rule | Remove-NetFirewallRule -ErrorAction Stop }
        catch { $failures += "删除防火墙规则失败: $name : $_" }
    }
}
if ($failures.Count -gt 0) { throw ($failures -join '; ') }
`

func configureFirewall(index uint32, ip netip.Addr, run func(string) error) error {
	if !ip.Is4() {
		return fmt.Errorf("虚拟网卡需要有效的 IPv4 地址")
	}
	subnet := netip.PrefixFrom(ip, 24).Masked().String()
	// The local destination is deliberately unrestricted: received broadcasts
	// and multicast packets do not have the interface's unicast IP as destination.
	script := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
%s
$adapter = Get-NetAdapter -InterfaceIndex %d -ErrorAction Stop
if (@($adapter).Count -ne 1 -or -not $adapter.Name) { throw '无法确定虚拟网卡接口名称' }
$common = @{ PolicyStore='PersistentStore'; InterfaceAlias=$adapter.Name; RemoteAddress='%s'; Action='Allow'; Enabled='True'; Profile='Any'; Description='LanLink VLAN room rule v1'; Group='LanLink VLAN' }
New-NetFirewallRule @common -Name 'LanLink-VLAN-Inbound' -DisplayName 'LanLink VLAN Inbound' -Direction Inbound | Out-Null
$common.RemoteAddress = @($common.RemoteAddress, '224.0.0.0/4', '255.255.255.255')
New-NetFirewallRule @common -Name 'LanLink-VLAN-Outbound' -DisplayName 'LanLink VLAN Outbound' -Direction Outbound | Out-Null
`, firewallCleanup, index, subnet)
	return run(script)
}

func clearFirewall(run func(string) error) error {
	if err := run("$ErrorActionPreference = 'Stop'\n" + firewallCleanup); err != nil {
		return fmt.Errorf("清理虚拟局域网防火墙规则失败：%w", err)
	}
	return nil
}

func runFirewallScript(script string) error {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	units := utf16.Encode([]rune(script))
	encoded := make([]byte, len(units)*2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(encoded[i*2:], unit)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(encoded))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("防火墙操作超时：%w", ctx.Err())
		}
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
