//go:build !windows

package statehub

import (
	"fmt"
	"lanlink/core/service/vlan"
)

func checkVLANAdministrator() error { return fmt.Errorf("虚拟局域网目前仅支持 Windows") }
func vlanLocalExclusions() ([]uint8, error) {
	return nil, fmt.Errorf("虚拟局域网目前仅支持 Windows")
}
func newVLAN(func(string, ...any)) (vlanService, error) {
	return nil, fmt.Errorf("虚拟局域网目前仅支持 Windows")
}

func (h *StateHub) DiagnoseVLAN() vlan.Diagnosis {
	return vlan.Diagnosis{IfaceName: vlan.InterfaceName, Error: "虚拟局域网目前仅支持 Windows"}
}
