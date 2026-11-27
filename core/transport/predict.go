package transport

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

// Detection of a peer behind carrier-grade NAT usually fails for one reason:
// the peer's mapped port towards us is *not* the port STUN revealed, because
// the mapping is per destination. Its checklist still reaches us, but our
// replies die on its filter. Answering that requires us to send first, to the
// port it will actually use - which is unknown but predictable, because
// carriers allocate ports in short runs inside a per-user block.

const (
	predictDenseRadius  = 24   // ±24 around the observed port, step 1
	predictSparseRadius = 1024 // 运营商端口块常为几百到一千，稀疏环覆盖整个块
	predictSparseStep   = 32
	predictMaxUnique    = 72  // 每个锚点上限：候选太多会把候选对和包量炸开
	predictPeerLimit    = 128 // 每个成员累计上限
)

// predictedPorts returns candidate ports near observed, nearest first. Two dense
// ports are emitted for every sparse one, so a truncated list still covers both
// the immediate neighbourhood and a whole carrier block.
func predictedPorts(observed int) []int {
	if observed < 1 || observed > 65535 {
		return nil
	}
	seen := map[int]bool{observed: true}
	out := make([]int, 0, predictMaxUnique)
	add := func(port int) bool {
		if port < 1 || port > 65535 || seen[port] {
			return true
		}
		seen[port] = true
		out = append(out, port)
		return len(out) < predictMaxUnique
	}
	dense := make([]int, 0, predictDenseRadius*2)
	for step := 1; step <= predictDenseRadius; step++ {
		dense = append(dense, observed+step, observed-step)
	}
	sparse := make([]int, 0, 2*predictSparseRadius/predictSparseStep)
	for step := predictSparseStep; step <= predictSparseRadius; step += predictSparseStep {
		sparse = append(sparse, observed+step, observed-step)
	}
	for di, si := 0, 0; di < len(dense) || si < len(sparse); {
		for emitted := 0; emitted < 2 && di < len(dense); emitted++ {
			if !add(dense[di]) {
				return out
			}
			di++
		}
		if si < len(sparse) {
			if !add(sparse[si]) {
				return out
			}
			si++
		}
	}
	return out
}

// predictableCandidate reports whether a remote UDP candidate is worth
// expanding. Only server- and peer-reflexive endpoints carry a NAT mapping that
// a peer-side allocation may shift.
func predictableCandidate(raw string) (addr string, port int, ufrag string, ok bool) {
	wire, err := ice.UnmarshalCandidate(strings.TrimPrefix(strings.TrimSpace(raw), "candidate:"))
	if err != nil {
		return "", 0, "", false
	}
	if wire.NetworkType() != ice.NetworkTypeUDP4 {
		return "", 0, "", false
	}
	switch wire.Type() {
	case ice.CandidateTypeServerReflexive, ice.CandidateTypePeerReflexive:
	default:
		return "", 0, "", false
	}
	if ext, found := wire.GetExtension("ufrag"); found {
		ufrag = ext.Value
	}
	return wire.Address(), wire.Port(), ufrag, true
}

// predictCandidates builds trickle candidates for ports the peer's NAT may
// allocate next. They are marked server-reflexive because that is what they are
// from our point of view: a mapped endpoint we were told about.
func predictCandidates(base webrtc.ICECandidateInit) []webrtc.ICECandidateInit {
	addr, port, ufrag, ok := predictableCandidate(base.Candidate)
	if !ok {
		return nil
	}
	if ufrag == "" && base.UsernameFragment != nil {
		ufrag = *base.UsernameFragment
	}
	ports := predictedPorts(port)
	out := make([]webrtc.ICECandidateInit, 0, len(ports))
	for i, predicted := range ports {
		line := fmt.Sprintf("candidate:%d 1 udp %d %s %d typ srflx raddr %s rport %d",
			1900000000+i, 1694498815-i, addr, predicted, addr, predicted)
		if ufrag != "" {
			line += " ufrag " + ufrag
		}
		init := webrtc.ICECandidateInit{Candidate: line, SDPMid: base.SDPMid, SDPMLineIndex: base.SDPMLineIndex}
		if ufrag != "" {
			frag := ufrag
			init.UsernameFragment = &frag
		}
		out = append(out, init)
	}
	return out
}

// predictionKey deduplicates predicted ports per peer generation.
func predictionKey(addr string, port int) string {
	return addr + ":" + strconv.Itoa(port)
}
