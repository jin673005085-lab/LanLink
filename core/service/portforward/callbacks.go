package portforward

import (
	"sync"

	"github.com/pion/webrtc/v4"
)

const (
	eventOpen = iota
	eventClose
	eventLow
)

// Pion retains DataChannels until the PeerConnection is closed. Its callbacks
// therefore hold only this clearable indirection, not queues, sockets or the
// Service. Never replace Pion's OnOpen/OnClose handlers during cleanup: those
// setters reset an internal sync.Once which may still be executing.
type channelCallbacks struct {
	mu        sync.RWMutex
	closed    bool
	onOpen    func()
	onClose   func()
	onLow     func()
	onMessage func(webrtc.DataChannelMessage)
	onError   func(error)
}

func (h *channelCallbacks) clear() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	h.onOpen, h.onClose, h.onLow = nil, nil, nil
	h.onMessage, h.onError = nil, nil
}

func (h *channelCallbacks) event(event int) {
	h.mu.RLock()
	var fn func()
	switch event {
	case eventOpen:
		fn = h.onOpen
	case eventClose:
		fn = h.onClose
	case eventLow:
		fn = h.onLow
	}
	h.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (h *channelCallbacks) message(message webrtc.DataChannelMessage) {
	h.mu.RLock()
	fn := h.onMessage
	h.mu.RUnlock()
	if fn != nil {
		fn(message)
	}
}

func (h *channelCallbacks) failure(err error) {
	h.mu.RLock()
	fn := h.onError
	h.mu.RUnlock()
	if fn != nil {
		fn(err)
	}
}
