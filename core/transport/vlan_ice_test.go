package transport

import (
	"net"
	"testing"

	pionnet "github.com/pion/transport/v5"
)

type iceInterfaceFixture struct {
	pionnet.Net
	interfaces []*pionnet.Interface
}

func (f iceInterfaceFixture) Interfaces() ([]*pionnet.Interface, error) {
	return f.interfaces, nil
}

func TestVLANICEExcludesOnlyLanLink(t *testing.T) {
	lanLink := pionnet.NewInterface(net.Interface{Name: "LANLINK"})
	wifi := pionnet.NewInterface(net.Interface{Name: "WLAN"})
	other := pionnet.NewInterface(net.Interface{Name: "Other VPN"})
	fixture := iceInterfaceFixture{interfaces: []*pionnet.Interface{wifi, lanLink, other}}
	got, err := (vlanICENet{Net: fixture}).Interfaces()
	if err != nil || len(got) != 2 || got[0] != wifi || got[1] != other || fixture.interfaces[1] != lanLink {
		t.Fatalf("ICE 接口过滤结果错误：%v, %v", got, err)
	}
}
