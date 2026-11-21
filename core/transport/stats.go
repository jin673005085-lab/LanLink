package transport

import (
	"strings"
	"time"

	"github.com/pion/webrtc/v4"
)

// GameBytes contains cumulative Pion DataChannel payload counters.
type GameBytes struct{ Up, Down uint64 }

func (b *GameBytes) Add(other GameBytes) {
	b.Up += other.Up
	b.Down += other.Down
}

type ChannelBytes struct {
	Label string
	GameBytes
}

type PeerStats struct {
	PeerInfo
	State          webrtc.PeerConnectionState
	Route          string
	RTT            time.Duration
	Probes, Missed uint64
	Channels       []ChannelBytes
	Total          GameBytes
}

type RoomStats struct {
	Peers     []PeerStats
	Retired   GameBytes
	SignalUp  bool
	SignalRTT time.Duration
}

func (r *Room) Stats() RoomStats {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := RoomStats{Retired: r.retired, SignalUp: r.ws != nil, SignalRTT: r.signalRTT}
	for _, p := range r.peers {
		s := PeerStats{PeerInfo: p.info, State: p.pc.ConnectionState()}
		if s.State == webrtc.PeerConnectionStateConnected {
			if pair := selectedPair(p); pair != nil {
				s.Route = "direct"
				if isRelay(pair) {
					s.Route = "relay"
				}
			}
			p.probeMu.Lock()
			s.RTT, s.Probes, s.Missed = p.rtt, p.probeCount, p.probeMissed
			p.probeMu.Unlock()
		}
		s.Total = gameStats(p, &s.Channels)
		out.Peers = append(out.Peers, s)
	}
	return out
}

func gameStats(p *peer, channels *[]ChannelBytes) (total GameBytes) {
	for _, v := range p.pc.GetStats() {
		s, ok := v.(webrtc.DataChannelStats)
		if !ok || !isGameChannel(s.Label) {
			continue
		}
		b := GameBytes{s.BytesSent, s.BytesReceived}
		total.Add(b)
		if channels != nil && b != (GameBytes{}) {
			*channels = append(*channels, ChannelBytes{s.Label, b})
		}
	}
	return total
}

// Called under the room lock so a peer's counters appear in exactly one bucket.
func (r *Room) detachPeer(id string) *peer {
	p := r.peers[id]
	if p != nil {
		r.retired.Add(gameStats(p, nil))
		delete(r.peers, id)
	}
	return p
}

func selectedPair(p *peer) *webrtc.ICECandidatePair {
	sctp := p.pc.SCTP()
	if sctp == nil || sctp.Transport() == nil || sctp.Transport().ICETransport() == nil {
		return nil
	}
	pair, _ := sctp.Transport().ICETransport().GetSelectedCandidatePair()
	return pair
}

func isRelay(pair *webrtc.ICECandidatePair) bool {
	return pair.Local.Typ == webrtc.ICECandidateTypeRelay || pair.Remote.Typ == webrtc.ICECandidateTypeRelay
}

func isGameChannel(label string) bool {
	return label == streamLabel || strings.HasPrefix(label, "lanlink/pf/tcp/v2/") || strings.HasPrefix(label, "lanlink/pf/udp/") || strings.HasPrefix(label, "lanlink/pf/manual/v1/")
}
