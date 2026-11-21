package vlan

import (
	"encoding/binary"
	"net/netip"
)

const MTU = 1200
const groupFrame = 0x91

var limitedBroadcast = netip.AddrFrom4([4]byte{255, 255, 255, 255})

func packetIPs(packet []byte) (src, dst netip.Addr, ok bool) {
	if len(packet) < 20 || len(packet) > MTU || packet[0]>>4 != 4 || int(binary.BigEndian.Uint16(packet[2:4])) != len(packet) {
		return src, dst, false
	}
	headerLen := int(packet[0]&15) * 4
	if headerLen < 20 || headerLen > len(packet) {
		return src, dst, false
	}
	for options := packet[20:headerLen]; len(options) > 0 && options[0] != 0; {
		if options[0] == 1 {
			options = options[1:]
			continue
		}
		// Source routing could deliver the injected packet outside the virtual subnet.
		if options[0] == 131 || options[0] == 137 || len(options) < 2 || options[1] < 2 || int(options[1]) > len(options) {
			return src, dst, false
		}
		options = options[options[1]:]
	}
	return netip.AddrFrom4([4]byte(packet[12:16])), netip.AddrFrom4([4]byte(packet[16:20])), true
}

func groupDestination(dst, local netip.Addr) bool {
	broadcast := local.As4()
	broadcast[3] = 255
	return dst.IsMulticast() || dst == limitedBroadcast || dst == netip.AddrFrom4(broadcast)
}

func noisyUDP(packet []byte) bool {
	headerLen := int(packet[0]&15) * 4
	// Later fragments carry no UDP ports. Dropping the first prevents reassembly.
	if packet[9] != 17 || binary.BigEndian.Uint16(packet[6:8])&0x1fff != 0 {
		return false
	}
	if len(packet)-headerLen < 8 {
		return true
	}
	switch binary.BigEndian.Uint16(packet[headerLen+2 : headerLen+4]) {
	case 137, 138, 1900, 5353, 5355:
		return true
	}
	return false
}
