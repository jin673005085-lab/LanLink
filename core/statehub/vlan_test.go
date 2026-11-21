package statehub

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pion/webrtc/v4"
	"lanlink/core/transport"
)

type testVLANService struct {
	closed atomic.Int32
	filter atomic.Bool
}

func (*testVLANService) Attach(*transport.Room) error  { return nil }
func (s *testVLANService) SetNoiseFilter(enabled bool) { s.filter.Store(enabled) }

func (*testVLANService) Matches(transport.PeerInfo, *webrtc.DataChannel) bool { return false }
func (*testVLANService) Handle(transport.PeerInfo, *webrtc.DataChannel)       {}
func (s *testVLANService) Close()                                             { s.closed.Add(1) }

func TestVLANSettingsLockedDuringRoom(t *testing.T) {
	h := New("http://127.0.0.1:1")
	defer h.Close()
	settings := h.Settings()
	if settings.VLAN {
		t.Fatal("VLAN should default to off")
	}
	settings.VLAN = true
	if err := h.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.mu.Lock()
	h.session = &roomSession{ctx: ctx, cancel: cancel}
	h.mu.Unlock()
	settings.VLAN = false
	if err := h.SetSettings(settings); err == nil {
		t.Fatal("changed VLAN during room")
	}
	if !h.Sample().VLAN.Enabled {
		t.Fatal("snapshot lost the selected VLAN mode")
	}
	svc := &testVLANService{}
	h.session.vlan = svc
	h.SetVLANNoiseFilter(false)
	if h.Settings().VLANNoiseFilter || svc.filter.Load() {
		t.Fatal("disabled filter was not applied in-room")
	}
	h.SetVLANNoiseFilter(true)
	if !h.Settings().VLANNoiseFilter || !svc.filter.Load() {
		t.Fatal("enabled filter was not applied in-room")
	}
	if !h.Settings().VLAN {
		t.Fatal("locked setting changed")
	}
}

func TestVLANClosedOnceWhenLeaveAndRoomEndRace(t *testing.T) {
	h := New("")
	defer h.Close()
	ctx, cancel := context.WithCancel(context.Background())
	svc := &testVLANService{}
	s := &roomSession{ctx: ctx, cancel: cancel, vlan: svc}
	h.session = s
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = h.Leave() }()
	go func() { defer wg.Done(); h.roomEnded(s, nil) }()
	wg.Wait()
	if svc.closed.Load() != 1 || ctx.Err() == nil {
		t.Fatalf("closed %d times; context error %v", svc.closed.Load(), ctx.Err())
	}
}
