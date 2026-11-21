//go:build windows

package vlan

import (
	"errors"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestMulticastRouteScopeAndOwnership(t *testing.T) {
	for _, test := range []struct {
		result        error
		owned, failed bool
	}{
		{nil, true, false}, {windows.ERROR_OBJECT_ALREADY_EXISTS, false, false}, {syscall.ERROR_ACCESS_DENIED, false, true},
	} {
		owned, err := installMulticastRoute(42, func(name string, p unsafe.Pointer) error {
			row := (*windows.MibIpForwardRow2)(p)
			dest := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.DestinationPrefix.Prefix))
			if name != "CreateIpForwardEntry2" || row.InterfaceIndex != 42 || row.DestinationPrefix.PrefixLength != 32 || dest.Family != windows.AF_INET || dest.Addr != [4]byte{224, 0, 2, 60} || row.NextHop.Family != windows.AF_INET {
				t.Fatalf("wrong multicast route: %+v, destination %+v", row, dest)
			}
			return test.result
		})
		if owned != test.owned || (err != nil) != test.failed {
			t.Fatalf("owned %v, err %v", owned, err)
		}
	}
}

func TestMulticastRouteRemoval(t *testing.T) {
	for _, result := range []error{nil, windows.ERROR_NOT_FOUND, syscall.ERROR_ACCESS_DENIED} {
		err := removeMulticastRoute(42, func(name string, p unsafe.Pointer) error {
			row := (*windows.MibIpForwardRow2)(p)
			if name != "DeleteIpForwardEntry2" || row.InterfaceIndex != 42 || row.DestinationPrefix.PrefixLength != 32 {
				t.Fatal("wrong route deleted")
			}
			return result
		})
		if (err != nil) != errors.Is(result, syscall.ERROR_ACCESS_DENIED) {
			t.Fatalf("result %v, error %v", result, err)
		}
	}
}

func TestMulticastRouteLifecycle(t *testing.T) {
	a := &adapter{index: 42}
	var calls []string
	call := func(name string, _ unsafe.Pointer) error { calls = append(calls, name); return nil }
	if err := a.ensureMulticastRoute(call); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureMulticastRoute(call); err != nil {
		t.Fatal(err)
	}
	if err := a.clearMulticastRoute(call); err != nil {
		t.Fatal(err)
	}
	if err := a.clearMulticastRoute(call); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != "CreateIpForwardEntry2" || calls[1] != "DeleteIpForwardEntry2" || a.multicastRouteOwned {
		t.Fatalf("calls %v, owned %v", calls, a.multicastRouteOwned)
	}
	if err := a.ensureMulticastRoute(func(string, unsafe.Pointer) error { return windows.ERROR_OBJECT_ALREADY_EXISTS }); err != nil {
		t.Fatal(err)
	}
	if err := a.clearMulticastRoute(func(string, unsafe.Pointer) error { t.Fatal("removed an existing route"); return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestMulticastRouteFailureRetainsOwnership(t *testing.T) {
	a := &adapter{index: 42}
	denied := func(string, unsafe.Pointer) error { return syscall.ERROR_ACCESS_DENIED }
	if err := a.ensureMulticastRoute(denied); !errors.Is(err, syscall.ERROR_ACCESS_DENIED) || a.multicastRouteOwned {
		t.Fatalf("failed create left ownership: %v, %v", a.multicastRouteOwned, err)
	}
	a.multicastRouteOwned = true
	if err := a.clearMulticastRoute(denied); !errors.Is(err, syscall.ERROR_ACCESS_DENIED) || !a.multicastRouteOwned {
		t.Fatalf("failed removal lost ownership: %v, %v", a.multicastRouteOwned, err)
	}
}
