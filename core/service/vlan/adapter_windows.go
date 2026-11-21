//go:build windows

package vlan

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wintun"
)

var ownAdapters = struct {
	sync.Mutex
	indices map[uint32]bool
}{indices: make(map[uint32]bool)}

var ipHelper = windows.NewLazySystemDLL("iphlpapi.dll")

// CheckAdministrator reports whether the process has an elevated token.
func CheckAdministrator() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return fmt.Errorf("请以管理员身份运行 LanLink，才能创建虚拟网卡：%w", os.ErrPermission)
	}
	return nil
}

// LocalExclusions returns the third octets of occupied 10.26.x.0/24 networks.
func LocalExclusions() ([]uint8, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("获取本机网卡失败: %w", err)
	}
	var occupied [256]bool
	active := make(map[uint32]bool)
	ownAdapters.Lock()
	defer ownAdapters.Unlock()
	for _, iface := range interfaces {
		index := uint32(iface.Index)
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || ownAdapters.indices[index] {
			continue
		}
		active[index] = true
		addrs, err := iface.Addrs()
		if err != nil {
			return nil, fmt.Errorf("获取网卡 %s 的地址失败: %w", iface.Name, err)
		}
		for _, addr := range addrs {
			if prefix, err := netip.ParsePrefix(addr.String()); err == nil {
				markExclusions(&occupied, prefix)
			}
		}
	}
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_INET, &table); err != nil {
		return nil, fmt.Errorf("获取本机 IPv4 路由失败: %w", err)
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	for _, route := range table.Rows() {
		if !active[route.InterfaceIndex] || route.Loopback != 0 || route.DestinationPrefix.PrefixLength == 0 {
			continue
		}
		p := route.DestinationPrefix
		if p.Prefix.Family == windows.AF_INET && p.PrefixLength <= 32 {
			addr := (*windows.RawSockaddrInet4)(unsafe.Pointer(&p.Prefix)).Addr
			markExclusions(&occupied, netip.PrefixFrom(netip.AddrFrom4(addr), int(p.PrefixLength)))
		}
	}
	result := make([]uint8, 0)
	for i, used := range occupied {
		if used {
			result = append(result, uint8(i))
		}
	}
	return result, nil
}

func markExclusions(occupied *[256]bool, prefix netip.Prefix) {
	if !prefix.IsValid() || !prefix.Addr().Is4() {
		return
	}
	for i := range occupied {
		candidate := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 26, byte(i), 0}), 24)
		if prefix.Overlaps(candidate) {
			occupied[i] = true
		}
	}
}

type adapter struct {
	tun                 *wintun.Adapter
	session             wintun.Session
	index               uint32
	ip                  netip.Addr
	manualRoute         bool
	multicastRouteOwned bool
	firewallManaged     bool
	lock                windows.Handle
	mu                  sync.Mutex
	closed              bool
	stop                chan struct{}
	readers             sync.WaitGroup
}

func newAdapter() (*adapter, error) {
	if err := CheckAdministrator(); err != nil {
		return nil, err
	}
	lock, err := acquireAdapterLock(`Global\LanLink-VLAN-Adapter`)
	if err != nil {
		return nil, err
	}
	keepLock := false
	defer func() {
		if !keepLock {
			_ = windows.CloseHandle(lock)
		}
	}()
	if err := loadWintun(); err != nil {
		return nil, err
	}
	tun, err := wintun.CreateAdapter("LanLink", "Wintun", nil)
	if err != nil {
		return nil, fmt.Errorf("创建 LanLink 虚拟网卡失败: %w", err)
	}
	luid := tun.LUID()
	var index uint32
	proc := ipHelper.NewProc("ConvertInterfaceLuidToIndex")
	if err := proc.Find(); err != nil {
		_ = tun.Close()
		return nil, fmt.Errorf("查询虚拟网卡失败: %w", err)
	}
	if code, _, _ := proc.Call(uintptr(unsafe.Pointer(&luid)), uintptr(unsafe.Pointer(&index))); code != 0 {
		_ = tun.Close()
		return nil, fmt.Errorf("查询虚拟网卡失败: %w", syscall.Errno(code))
	}
	session, err := tun.StartSession(wintun.RingCapacityMin)
	if err != nil {
		_ = tun.Close()
		return nil, fmt.Errorf("启动虚拟网卡失败: %w", err)
	}
	ownAdapters.Lock()
	ownAdapters.indices[index] = true
	ownAdapters.Unlock()
	keepLock = true
	return &adapter{tun: tun, session: session, index: index, lock: lock, stop: make(chan struct{})}, nil
}

func acquireAdapterLock(name string) (windows.Handle, error) {
	ptr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, fmt.Errorf("创建虚拟网卡进程锁失败: %w", err)
	}
	handle, err := windows.CreateMutex(nil, false, ptr)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(handle)
		return 0, errors.New("LanLink 虚拟网卡已被另一个实例使用，请先关闭该实例")
	}
	if err != nil {
		return 0, fmt.Errorf("创建虚拟网卡进程锁失败: %w", err)
	}
	return handle, nil
}

func (a *adapter) Configure(ip netip.Addr) error {
	if a.closed {
		return errors.New("虚拟网卡已关闭")
	}
	if !ip.Is4() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() {
		return errors.New("虚拟网卡需要有效的 IPv4 地址")
	}
	if a.ip == ip {
		return nil
	}
	var manualRoute bool
	configure := func() error {
		if err := configureIPv4Interface(a.index, callIPHelper); err != nil {
			return err
		}
		addr := windows.MibUnicastIpAddressRow{}
		init := ipHelper.NewProc("InitializeUnicastIpAddressEntry")
		if err := init.Find(); err != nil {
			return fmt.Errorf("初始化虚拟 IPv4 地址（InitializeUnicastIpAddressEntry）失败：%w", err)
		}
		init.Call(uintptr(unsafe.Pointer(&addr)))
		addr.InterfaceIndex = a.index
		addr.OnLinkPrefixLength = 24
		sock := (*windows.RawSockaddrInet4)(unsafe.Pointer(&addr.Address))
		sock.Family, sock.Addr = windows.AF_INET, ip.As4()
		if err := callIPHelper("CreateUnicastIpAddressEntry", unsafe.Pointer(&addr)); err != nil {
			return fmt.Errorf("设置虚拟 IPv4 地址（CreateUnicastIpAddressEntry）失败：%w", err)
		}
		route := a.subnetRoute(ip)
		routeErr := callIPHelper("CreateIpForwardEntry2", unsafe.Pointer(&route))
		if routeErr != nil && !errors.Is(routeErr, windows.ERROR_OBJECT_ALREADY_EXISTS) {
			return fmt.Errorf("添加虚拟网段路由失败：%w", routeErr)
		}
		manualRoute = routeErr == nil
		if err := a.ensureMulticastRoute(callIPHelper); err != nil {
			return fmt.Errorf("添加组播路由失败：%w", err)
		}
		a.firewallManaged = true
		if err := configureFirewall(a.index, ip, runFirewallScript); err != nil {
			return fmt.Errorf("配置虚拟局域网防火墙失败：%w", err)
		}
		if a.ip.IsValid() {
			oldRoute := a.subnetRoute(a.ip)
			if oldRoute.DestinationPrefix == route.DestinationPrefix {
				manualRoute = manualRoute || a.manualRoute
			} else if a.manualRoute {
				if err := callIPHelper("DeleteIpForwardEntry2", unsafe.Pointer(&oldRoute)); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
					return fmt.Errorf("删除旧虚拟网段路由失败：%w", err)
				}
			}
			sock.Addr = a.ip.As4()
			if err := callIPHelper("DeleteUnicastIpAddressEntry", unsafe.Pointer(&addr)); err != nil {
				return fmt.Errorf("删除旧虚拟 IPv4 地址失败：%w", err)
			}
		}
		return nil
	}
	if err := configure(); err != nil {
		if closeErr := a.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("清理虚拟网卡失败：%w", closeErr))
		}
		return fmt.Errorf("配置虚拟网卡失败：%w", err)
	}
	a.ip, a.manualRoute = ip, manualRoute
	return nil
}

func configureIPv4Interface(index uint32, call func(string, unsafe.Pointer) error) error {
	row := windows.MibIpInterfaceRow{Family: windows.AF_INET, InterfaceIndex: index}
	if err := call("GetIpInterfaceEntry", unsafe.Pointer(&row)); err != nil {
		return fmt.Errorf("读取虚拟网卡 IPv4 参数（GetIpInterfaceEntry）失败：%w", err)
	}
	// SetIpInterfaceEntry requires a zero SitePrefixLength for IPv4, even if Get returned a nonzero value.
	row.SitePrefixLength = 0
	row.NlMtu, row.Metric, row.UseAutomaticMetric = MTU, 5, 0
	if err := call("SetIpInterfaceEntry", unsafe.Pointer(&row)); err != nil {
		return fmt.Errorf("设置虚拟网卡 MTU 和接口跃点数（SetIpInterfaceEntry）失败：%w", err)
	}
	return nil
}

func (a *adapter) subnetRoute(ip netip.Addr) windows.MibIpForwardRow2 {
	addr := ip.As4()
	addr[3] = 0
	row := windows.MibIpForwardRow2{InterfaceIndex: a.index, Protocol: windows.MIB_IPPROTO_NETMGMT,
		ValidLifetime: ^uint32(0), PreferredLifetime: ^uint32(0), Metric: 0}
	row.DestinationPrefix.PrefixLength = 24
	dest := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.DestinationPrefix.Prefix))
	dest.Family, dest.Addr = windows.AF_INET, addr
	row.NextHop.Family = windows.AF_INET
	return row
}

func callIPHelper(name string, row unsafe.Pointer) error {
	proc := ipHelper.NewProc(name)
	if err := proc.Find(); err != nil {
		return err
	}
	if code, _, _ := proc.Call(uintptr(row)); code != 0 {
		return syscall.Errno(code)
	}
	return nil
}

func (a *adapter) Read(ctx context.Context) ([]byte, error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, errors.New("虚拟网卡已关闭")
	}
	a.readers.Add(1)
	a.mu.Unlock()
	defer a.readers.Done()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		select {
		case <-a.stop:
			return nil, errors.New("虚拟网卡已关闭")
		default:
		}
		packet, err := a.session.ReceivePacket()
		if err == nil {
			copyPacket := append([]byte(nil), packet...)
			a.session.ReleaseReceivePacket(packet)
			return copyPacket, nil
		}
		if !errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return nil, fmt.Errorf("读取虚拟网卡失败: %w", err)
		}
		status, err := windows.WaitForSingleObject(a.session.ReadWaitEvent(), 100)
		if err != nil {
			return nil, fmt.Errorf("等待虚拟网卡数据失败: %w", err)
		}
		if status != windows.WAIT_OBJECT_0 && status != uint32(windows.WAIT_TIMEOUT) {
			return nil, fmt.Errorf("等待虚拟网卡数据失败: 状态 %d", status)
		}
	}
}

func (a *adapter) Write(packet []byte) error {
	if a.closed {
		return errors.New("虚拟网卡已关闭")
	}
	if len(packet) == 0 || len(packet) > wintun.PacketSizeMax {
		return errors.New("虚拟网卡数据包长度无效")
	}
	buffer, err := a.session.AllocateSendPacket(len(packet))
	if err != nil {
		return fmt.Errorf("写入虚拟网卡失败: %w", err)
	}
	copy(buffer, packet)
	a.session.SendPacket(buffer)
	return nil
}

func (a *adapter) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	close(a.stop)
	a.mu.Unlock()
	a.readers.Wait()
	routeErr := a.clearMulticastRoute(callIPHelper)
	var firewallErr error
	if a.firewallManaged {
		firewallErr = clearFirewall(runFirewallScript)
	}
	a.session.End()
	err := a.tun.Close()
	lockErr := windows.CloseHandle(a.lock)
	ownAdapters.Lock()
	delete(ownAdapters.indices, a.index)
	ownAdapters.Unlock()
	if err != nil {
		err = fmt.Errorf("关闭虚拟网卡失败: %w", err)
	}
	if lockErr != nil {
		lockErr = fmt.Errorf("释放虚拟网卡进程锁失败: %w", lockErr)
	}
	return errors.Join(routeErr, firewallErr, err, lockErr)
}
