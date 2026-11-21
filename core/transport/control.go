package transport

import (
	"encoding/binary"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

func (r *Room) attachControl(p *peer, dc *webrtc.DataChannel) {
	p.mu.Lock()
	if p.control != nil || !dc.Ordered() || dc.MaxRetransmits() != nil || dc.MaxPacketLifeTime() != nil {
		p.mu.Unlock()
		_ = dc.Close()
		return
	}
	p.control = dc
	p.mu.Unlock()
	var mu sync.Mutex
	var sequence, pending uint64
	var sent time.Time
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if m.IsString || len(m.Data) != 9 {
			return
		}
		switch m.Data[0] {
		case 1:
			pong := append([]byte(nil), m.Data...)
			pong[0] = 2
			_ = dc.Send(pong)
		case 2:
			mu.Lock()
			valid := pending != 0 && binary.BigEndian.Uint64(m.Data[1:]) == pending
			rtt := time.Since(sent)
			if valid {
				pending = 0
				p.noteProbe(false, rtt)
			}
			mu.Unlock()
			if valid {
				r.cfg.Log("成员 %s ping RTT：%.1f ms", p.info.ID, float64(rtt)/float64(time.Millisecond))
			}
		}
	})
	var once sync.Once
	start := func() {
		once.Do(func() {
			go func() {
				ticker := time.NewTicker(2 * time.Second)
				defer ticker.Stop()
				for {
					if dc.ReadyState() != webrtc.DataChannelStateOpen {
						return
					}
					mu.Lock()
					if pending != 0 {
						p.noteProbe(true, 0)
					}
					sequence++
					pending, sent = sequence, time.Now()
					packet := make([]byte, 9)
					packet[0] = 1
					binary.BigEndian.PutUint64(packet[1:], pending)
					mu.Unlock()
					if err := dc.Send(packet); err != nil {
						return
					}
					select {
					case <-r.ctx.Done():
						return
					case <-ticker.C:
					}
				}
			}()
		})
	}
	dc.OnOpen(start)
	if dc.ReadyState() == webrtc.DataChannelStateOpen {
		start()
	}
}

func (p *peer) noteProbe(missed bool, rtt time.Duration) {
	p.probeMu.Lock()
	defer p.probeMu.Unlock()
	i := p.probeIndex % uint64(len(p.probeOutcomes))
	if p.probeOutcomes[i] {
		p.probeMissed--
	}
	p.probeOutcomes[i] = missed
	if missed {
		p.probeMissed++
	}
	p.probeIndex++
	p.probeCount = min(p.probeIndex, uint64(len(p.probeOutcomes)))
	if rtt > 0 {
		p.rtt = rtt
	}
}
