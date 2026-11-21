package statehub

import (
	"context"
	"testing"
	"time"

	"lanlink/core/transport"
)

func TestTrafficWindow(t *testing.T) {
	start := time.Unix(0, 0)
	var history metricHistory
	sample := history.update(start.Add(time.Second), start, transport.GameBytes{Up: 100, Down: 200})
	if *sample.UpBPS != 100 || *sample.DownPeak != 200 {
		t.Fatalf("first sample: %+v", sample)
	}
	sample = history.update(start.Add(2*time.Second), start, transport.GameBytes{Up: 140, Down: 240})
	if *sample.UpBPS != 40 || *sample.UpPeak != 100 || *sample.UpTotal != 140 {
		t.Fatalf("second sample: %+v", sample)
	}
	sample = history.update(start.Add(61*time.Second), start, transport.GameBytes{Up: 140, Down: 240})
	if *sample.UpBPS != 0 || *sample.UpPeak != 40 {
		t.Fatalf("old peak should expire: %+v", sample)
	}
	sample = history.update(start.Add(62*time.Second), start, transport.GameBytes{})
	if *sample.DownBPS != 0 || *sample.DownPeak != 0 {
		t.Fatalf("counter reset produced traffic: %+v", sample)
	}
}

func TestQuality(t *testing.T) {
	for _, v := range []struct {
		rtt   time.Duration
		route string
		loss  float64
		want  string
	}{
		{25 * time.Millisecond, "direct", 0, "good"}, {100 * time.Millisecond, "relay", 0.2, "fair"}, {250 * time.Millisecond, "relay", 5, "poor"},
	} {
		q := quality(v.rtt, []Peer{{Conn: &v.route, Loss: &v.loss}})
		if q == nil || *q != v.want {
			t.Fatalf("quality(%+v) = %v", v, q)
		}
	}
	if quality(15*time.Millisecond, []Peer{{Conn: ptr("connecting")}}) != nil {
		t.Fatal("unmeasured peers had a quality rating")
	}
}

func TestRunPublishesSnapshot(t *testing.T) {
	h := New("")
	h.probedAt = time.Now()
	defer h.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan Snapshot, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		h.Run(ctx, func(s Snapshot) {
			select {
			case events <- s:
			case <-ctx.Done():
			}
		})
	}()
	select {
	case s := <-events:
		if s.Status != "idle" || s.Resource.CoreMemMB == nil {
			t.Fatalf("invalid initial event: %+v", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("state:update was not published")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("publisher did not stop")
	}
}
