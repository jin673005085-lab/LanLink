//go:build windows

package vlan

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"lanlink/core/transport"
)

func TestMarkExclusions(t *testing.T) {
	for _, tt := range []struct {
		prefix string
		want   []int
	}{
		{"10.26.42.7/32", []int{42}},
		{"10.26.42.99/23", []int{42, 43}},
		{"10.27.0.0/16", nil},
		{"2001:db8::/32", nil},
		{"10.0.0.0/8", []int{-1}},
	} {
		t.Run(tt.prefix, func(t *testing.T) {
			var got [256]bool
			markExclusions(&got, netip.MustParsePrefix(tt.prefix))
			for i, used := range got {
				want := len(tt.want) == 1 && tt.want[0] == -1
				for _, n := range tt.want {
					want = want || n == i
				}
				if used != want {
					t.Fatalf("subnet %d: got %v, want %v", i, used, want)
				}
			}
		})
	}
}

func TestReadCanceledBeforeWait(t *testing.T) {
	a := &adapter{stop: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Read(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Read() error = %v, want context.Canceled", err)
	}
}

func TestLocalExclusionsReadOnly(t *testing.T) {
	got, err := LocalExclusions()
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(got); i++ {
		if got[i] <= got[i-1] {
			t.Fatalf("exclusions are not sorted and unique: %v", got)
		}
	}
}

func TestAdapterLock(t *testing.T) {
	name := `Local\LanLink-VLAN-Test-` + strconv.Itoa(os.Getpid())
	if childName := os.Getenv("LANLINK_TEST_ADAPTER_LOCK"); childName != "" {
		if handle, err := acquireAdapterLock(childName); err == nil {
			windows.CloseHandle(handle)
			t.Fatal("child unexpectedly acquired held lock")
		}
		return
	}
	first, err := acquireAdapterLock(name)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := acquireAdapterLock(name); err == nil {
		windows.CloseHandle(second)
		windows.CloseHandle(first)
		t.Fatal("second lock unexpectedly succeeded")
	}
	child := exec.Command(os.Args[0], "-test.run=^TestAdapterLock$")
	child.Env = append(os.Environ(), "LANLINK_TEST_ADAPTER_LOCK="+name)
	if out, err := child.CombinedOutput(); err != nil {
		windows.CloseHandle(first)
		t.Fatalf("child lock check: %v: %s", err, out)
	}
	if err := windows.CloseHandle(first); err != nil {
		t.Fatal(err)
	}
	third, err := acquireAdapterLock(name)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	if err := windows.CloseHandle(third); err != nil {
		t.Fatal(err)
	}
}

func TestConfigureIPv4Interface(t *testing.T) {
	const index = 42
	var calls []string
	err := configureIPv4Interface(index, func(name string, ptr unsafe.Pointer) error {
		calls = append(calls, name)
		row := (*windows.MibIpInterfaceRow)(ptr)
		if row.Family != windows.AF_INET || row.InterfaceIndex != index {
			t.Fatalf("incorrect IPv4 interface: %+v", row)
		}
		if name == "GetIpInterfaceEntry" {
			row.SitePrefixLength, row.NlMtu, row.UseAutomaticMetric = 64, 1500, 1
			row.DadTransmits = 3
		} else if row.SitePrefixLength != 0 || row.NlMtu != MTU || row.Metric != 5 || row.UseAutomaticMetric != 0 || row.DadTransmits != 3 {
			t.Fatalf("incorrect IPv4 settings passed to Windows: %+v", row)
		}
		return nil
	})
	if err != nil || !slices.Equal(calls, []string{"GetIpInterfaceEntry", "SetIpInterfaceEntry"}) {
		t.Fatalf("unexpected IPv4 configuration: calls=%v err=%v", calls, err)
	}
}

// TestWindowsAdapterLifecycle creates and deletes a driver-backed adapter. Run explicitly from an elevated shell.
func TestWindowsAdapterLifecycle(t *testing.T) {
	if os.Getenv("LANLINK_TEST_WINTUN") != "1" {
		t.Skip("需管理员 PowerShell 和 LANLINK_TEST_WINTUN=1")
	}
	excluded, err := LocalExclusions()
	if err != nil {
		t.Fatal(err)
	}
	var ips []netip.Addr
	for i := 0; i < 256 && len(ips) < 2; i++ {
		if !slices.Contains(excluded, uint8(i)) {
			ips = append(ips, netip.AddrFrom4([4]byte{10, 26, byte(i), 2}))
		}
	}
	if len(ips) < 2 {
		t.Fatal("本机没有两个可用于换段测试的虚拟网段")
	}
	a, err := newAdapter()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	})
	check := func(dst windows.IpAddressPrefix, present bool) bool {
		var table *windows.MibIpForwardTable2
		if err := windows.GetIpForwardTable2(windows.AF_INET, &table); err != nil {
			t.Fatal(err)
		}
		defer windows.FreeMibTable(unsafe.Pointer(table))
		for _, row := range table.Rows() {
			if row.InterfaceIndex == a.index && row.DestinationPrefix == dst {
				return present
			}
		}
		return !present
	}
	for _, ip := range ips {
		if err := a.Configure(ip); err != nil {
			t.Fatal(err)
		}
		row := windows.MibIpInterfaceRow{Family: windows.AF_INET, InterfaceIndex: a.index}
		if err := callIPHelper("GetIpInterfaceEntry", unsafe.Pointer(&row)); err != nil || row.NlMtu != MTU || row.Metric != 5 {
			t.Fatalf("校验网卡参数：MTU=%d，metric=%d，错误=%v", row.NlMtu, row.Metric, err)
		}
		if !check(multicastRoute(a.index).DestinationPrefix, true) {
			t.Fatal("未找到 224.0.2.60/32 组播专用路由")
		}
		diagnosed := Diagnose(context.Background(), transport.VLANState{IP: ip, Subnet: netip.PrefixFrom(ip, 24).Masked()})
		if !diagnosed.Exists || diagnosed.Error != "" || !slices.Contains(diagnosed.Routes, "224.0.2.60/32") {
			t.Fatalf("VLAN 网卡诊断错误：%+v", diagnosed)
		}
		if !check(a.subnetRoute(ip).DestinationPrefix, true) {
			t.Fatalf("未找到虚拟 IP %s 的直连网段路由", ip)
		}
	}
	if !check(a.subnetRoute(ips[0]).DestinationPrefix, false) {
		t.Fatalf("旧路由未清理：%s", ips[0])
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !check(a.subnetRoute(ips[1]).DestinationPrefix, false) || !check(multicastRoute(a.index).DestinationPrefix, false) || adapterPresent(a.index) {
		if time.Now().After(deadline) {
			t.Fatal("退出五秒后仍存在 LanLink 网卡或路由")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func adapterPresent(index uint32) bool {
	_, err := net.InterfaceByIndex(int(index))
	return err == nil
}
