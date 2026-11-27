package transport

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

// LanLink negotiates one bundled data transport and thus one ufrag per SDP.
func sdpFragment(sdp string) string {
	for line := range strings.SplitSeq(sdp, "\n") {
		if frag, ok := strings.CutPrefix(strings.TrimSpace(line), "a=ice-ufrag:"); ok {
			return frag
		}
	}
	return ""
}

func candidateFragment(c webrtc.ICECandidateInit) string {
	// The pinned Pion puts the originating ufrag in the wire extension, even when ToJSON omits usernameFragment.
	if wire, err := ice.UnmarshalCandidate(strings.TrimPrefix(c.Candidate, "candidate:")); err == nil {
		if ext, ok := wire.GetExtension("ufrag"); ok {
			return ext.Value
		}
	}
	if c.UsernameFragment != nil {
		return *c.UsernameFragment
	}
	return ""
}

type candidateQueue struct {
	applied, stale int
	current        string
	retired        []string
	pending        []webrtc.ICECandidateInit
}

func (q *candidateQueue) add(c webrtc.ICECandidateInit, apply func(webrtc.ICECandidateInit) error) error {
	frag := candidateFragment(c)
	if frag != "" && slices.Contains(q.retired, frag) {
		q.stale++
		return nil
	}
	if q.current != "" && (frag == q.current || frag == "") {
		if err := apply(c); err != nil {
			return err
		}
		q.applied++
		return nil
	}
	if len(q.pending) >= 128 {
		return fmt.Errorf("ICE 候选数量超限")
	}
	q.pending = append(q.pending, c)
	return nil
}

func (q *candidateQueue) activate(frag string, apply func(webrtc.ICECandidateInit) error) error {
	if frag == "" {
		return fmt.Errorf("SDP 缺少 ICE ufrag")
	}
	if q.current != "" && frag != q.current {
		q.retired = append(q.retired, q.current)
		if len(q.retired) > 16 {
			q.retired = q.retired[1:]
		}
	}
	if q.current != frag {
		q.applied = 0
		q.stale = 0
	}
	q.current = frag
	pending := q.pending
	q.pending = nil
	for _, c := range pending {
		if err := q.add(c, apply); err != nil {
			return err
		}
	}
	return nil
}

// Caller holds p.mu so candidates cannot overtake the description announcing their generation.
func (r *Room) sendDescription(p *peer, desc *webrtc.SessionDescription) {
	frag := sdpFragment(desc.SDP)
	if p.localFrag != frag {
		p.localFrag = frag
		p.mapped = nil
	}
	r.enqueue(message{Type: desc.Type.String(), To: p.info.ID, SDP: desc})
	for i := range p.mapped {
		r.enqueue(message{Type: "ice", To: p.info.ID, Candidate: &p.mapped[i]})
	}
}
