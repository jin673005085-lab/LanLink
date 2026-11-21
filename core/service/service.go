// Package service defines the lifecycle and channel dispatch for room services.
package service

import (
	"lanlink/core/transport"

	"github.com/pion/webrtc/v4"
)

// Service handles the channels it owns. Dispatch must be synchronous so that
// the service can install its receive handlers before messages arrive.
type Service interface {
	Matches(transport.PeerInfo, *webrtc.DataChannel) bool
	Handle(transport.PeerInfo, *webrtc.DataChannel)
	Close()
}

// Dispatch gives a channel to the first matching service, or closes it.
func Dispatch(peer transport.PeerInfo, dc *webrtc.DataChannel, services ...Service) {
	for _, s := range services {
		if s != nil && s.Matches(peer, dc) {
			s.Handle(peer, dc)
			return
		}
	}
	if dc != nil {
		_ = dc.Close()
	}
}
