package transport

import "github.com/pion/webrtc/v4"

const streamLabel = "lanlink/stream/v1"

// OpenStream creates a message-oriented channel to a room member. The receiver
// handles it with Config.OnStream; the channel closes with its PeerConnection.
func (r *Room) OpenStream(peer string, reliable bool) (*webrtc.DataChannel, error) {
	if reliable {
		return r.Open(r.ctx, peer, streamLabel, nil)
	}
	ordered, retries := false, uint16(0)
	return r.Open(r.ctx, peer, streamLabel, &webrtc.DataChannelInit{Ordered: &ordered, MaxRetransmits: &retries})
}

func validStream(dc *webrtc.DataChannel) bool {
	return dc.Ordered() && dc.MaxRetransmits() == nil && dc.MaxPacketLifeTime() == nil ||
		!dc.Ordered() && dc.MaxRetransmits() != nil && *dc.MaxRetransmits() == 0 && dc.MaxPacketLifeTime() == nil
}
