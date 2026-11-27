package transport

import "golang.org/x/sys/windows"

func init() {
	adapterDescription = func(index int) string {
		row := windows.MibIfRow2{InterfaceIndex: uint32(index)}
		if windows.GetIfEntry2Ex(0, &row) != nil {
			return ""
		}
		return windows.UTF16ToString(row.Description[:])
	}
}
