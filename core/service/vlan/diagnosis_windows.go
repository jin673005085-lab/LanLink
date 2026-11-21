package vlan

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"lanlink/core/transport"
)

func Diagnose(ctx context.Context, state transport.VLANState) Diagnosis {
	result := Diagnosis{IfaceName: InterfaceName, IPs: []string{}, Routes: []string{}, Members: []MemberPing{}}
	for id, ip := range state.Peers {
		result.Members = append(result.Members, MemberPing{ID: id, IP: ip.String()})
	}
	slices.SortFunc(result.Members, func(a, b MemberPing) int { return strings.Compare(a.ID, b.ID) })
	finish := func(err error) Diagnosis {
		result.Error = err.Error()
		for i := range result.Members {
			result.Members[i].Error = "网卡尚未就绪，无法执行 Ping"
		}
		return result
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return finish(fmt.Errorf("无法读取 Windows 网卡：%w", err))
	}
	var iface *net.Interface
	for i := range interfaces {
		if strings.EqualFold(interfaces[i].Name, InterfaceName) {
			iface = &interfaces[i]
			break
		}
	}
	if iface == nil {
		return finish(errors.New("未找到 LanLink 网卡。开启虚拟局域网并加入房间后再试。"))
	}
	result.Exists, result.IfaceName = true, iface.Name
	addrs, err := iface.Addrs()
	if err != nil {
		return finish(fmt.Errorf("无法读取网卡 IP：%w", err))
	}
	localReady := false
	for _, addr := range addrs {
		if prefix, err := netip.ParsePrefix(addr.String()); err == nil && prefix.Addr().Is4() {
			result.IPs = append(result.IPs, prefix.String())
			localReady = localReady || prefix.Addr() == state.IP
		}
	}
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_INET, &table); err != nil {
		return finish(fmt.Errorf("无法读取网卡路由：%w", err))
	}
	subnetReady := false
	for _, row := range table.Rows() {
		if row.InterfaceIndex == uint32(iface.Index) && row.DestinationPrefix.Prefix.Family == windows.AF_INET && row.DestinationPrefix.PrefixLength <= 32 {
			raw := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.DestinationPrefix.Prefix))
			prefix := netip.PrefixFrom(netip.AddrFrom4(raw.Addr), int(row.DestinationPrefix.PrefixLength))
			result.Routes = append(result.Routes, prefix.String())
			subnetReady = subnetReady || prefix == state.Subnet
		}
	}
	windows.FreeMibTable(unsafe.Pointer(table))
	slices.Sort(result.IPs)
	slices.Sort(result.Routes)
	var wg sync.WaitGroup
	if localReady && subnetReady {
		for i := range result.Members {
			wg.Add(1)
			go func(member *MemberPing) {
				defer wg.Done()
				pingMember(ctx, state.IP, state.Peers[member.ID], member)
			}(&result.Members[i])
		}
	}
	result.Firewall = firewallCategory(ctx, iface.Index)
	wg.Wait()
	if state.IP.IsValid() && (!localReady || !subnetReady) {
		return finish(errors.New("房间 IP 或网段路由尚未应用到网卡，请稍后重试。"))
	}
	return result
}

func firewallCategory(ctx context.Context, index int) string {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return "无法定位 Windows PowerShell"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	script := fmt.Sprintf("$ErrorActionPreference='Stop'; $p = Get-NetConnectionProfile | Where-Object InterfaceIndex -eq %d; if ($p) { $p.NetworkCategory }", index)
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return "无法读取 Windows 网络类别"
	}
	switch strings.TrimSpace(string(out)) {
	case "Private":
		return "专用网络"
	case "Public":
		return "公用网络"
	case "DomainAuthenticated":
		return "域网络"
	default:
		return "Windows 尚未为此接口分配网络类别"
	}
}

func pingMember(ctx context.Context, src, dst netip.Addr, result *MemberPing) {
	create := ipHelper.NewProc("IcmpCreateFile")
	send := ipHelper.NewProc("IcmpSendEcho2Ex")
	closeFile := ipHelper.NewProc("IcmpCloseHandle")
	for _, proc := range []*windows.LazyProc{create, send, closeFile} {
		if err := proc.Find(); err != nil {
			result.Error = "此系统不支持 IPv4 Ping"
			return
		}
	}
	handle, _, err := create.Call()
	if handle == uintptr(windows.InvalidHandle) {
		result.Error = fmt.Sprintf("无法初始化 Ping：%v", err)
		return
	}
	defer closeFile.Call(handle)
	const attempts = 3
	const timeoutCode = 11010 // IP_REQ_TIMED_OUT
	source, dest := src.As4(), dst.As4()
	addressValue := func(addr [4]byte) uintptr { return uintptr(binary.LittleEndian.Uint32(addr[:])) }
	var count int
	var sum float64
	for range attempts {
		if ctx.Err() != nil {
			result.Error = "Ping 已取消"
			return
		}
		var reply [128]byte
		payload := byte(1)
		n, _, callErr := send.Call(handle, 0, 0, 0, addressValue(source), addressValue(dest), uintptr(unsafe.Pointer(&payload)), 1, 0, uintptr(unsafe.Pointer(&reply[0])), uintptr(len(reply)), 900)
		if n == 0 {
			if !errors.Is(callErr, syscall.Errno(timeoutCode)) {
				result.Error = fmt.Sprintf("Ping 失败：%v", callErr)
				return
			}
			continue
		}
		status := binary.LittleEndian.Uint32(reply[4:8])
		if status == 0 && [4]byte(reply[:4]) == dest {
			count++
			sum += float64(binary.LittleEndian.Uint32(reply[8:12]))
		}
	}
	loss := float64(attempts-count) * 100 / attempts
	result.Loss = &loss
	if count == 0 {
		result.Error = "未收到 Ping 回应，请检查双方连接和防火墙"
		return
	}
	avg := sum / float64(count)
	result.RTTMS = &avg
}
