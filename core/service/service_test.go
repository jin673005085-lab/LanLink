package service

import (
	"testing"

	"lanlink/core/transport"

	"github.com/pion/webrtc/v4"
)

type testService struct{ matches, handled bool }

func (s *testService) Matches(transport.PeerInfo, *webrtc.DataChannel) bool { return s.matches }
func (s *testService) Handle(transport.PeerInfo, *webrtc.DataChannel)       { s.handled = true }
func (s *testService) Close()                                               {}

func TestDispatchUsesFirstMatchingService(t *testing.T) {
	a, b, c := &testService{}, &testService{matches: true}, &testService{matches: true}
	Dispatch(transport.PeerInfo{}, nil, a, b, c)
	if a.handled || !b.handled || c.handled {
		t.Fatal("通道没有交给第一个匹配的服务")
	}
	Dispatch(transport.PeerInfo{}, nil, a)
}
