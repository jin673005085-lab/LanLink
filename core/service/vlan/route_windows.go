//go:build windows

package vlan

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

func multicastRoute(index uint32) windows.MibIpForwardRow2 {
	row := windows.MibIpForwardRow2{InterfaceIndex: index, Protocol: windows.MIB_IPPROTO_NETMGMT,
		ValidLifetime: ^uint32(0), PreferredLifetime: ^uint32(0)}
	row.DestinationPrefix.PrefixLength = 32
	dest := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.DestinationPrefix.Prefix))
	dest.Family, dest.Addr = windows.AF_INET, [4]byte{224, 0, 2, 60}
	row.NextHop.Family = windows.AF_INET
	return row
}

func installMulticastRoute(index uint32, call func(string, unsafe.Pointer) error) (bool, error) {
	row := multicastRoute(index)
	err := call("CreateIpForwardEntry2", unsafe.Pointer(&row))
	if errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
		return false, nil
	}
	return err == nil, err
}

func (a *adapter) ensureMulticastRoute(call func(string, unsafe.Pointer) error) error {
	if a.multicastRouteOwned {
		return nil
	}
	owned, err := installMulticastRoute(a.index, call)
	if err == nil {
		a.multicastRouteOwned = owned
	}
	return err
}

func (a *adapter) clearMulticastRoute(call func(string, unsafe.Pointer) error) error {
	if !a.multicastRouteOwned {
		return nil
	}
	err := removeMulticastRoute(a.index, call)
	if err == nil {
		a.multicastRouteOwned = false
	}
	return err
}

func removeMulticastRoute(index uint32, call func(string, unsafe.Pointer) error) error {
	row := multicastRoute(index)
	if err := call("DeleteIpForwardEntry2", unsafe.Pointer(&row)); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
		return fmt.Errorf("删除组播路由失败：%w", err)
	}
	return nil
}
