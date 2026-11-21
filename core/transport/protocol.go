package transport

import "github.com/pion/webrtc/v4"

const protocolVersion = 1

type PeerInfo struct {
	ID        string `json:"id"`
	Role      string `json:"role"`
	VirtualIP string `json:"virtualIp,omitempty"`
}

type message struct {
	Version    int                        `json:"v"`
	Type       string                     `json:"type"`
	Room       string                     `json:"room,omitempty"`
	Self       string                     `json:"self,omitempty"`
	Host       string                     `json:"host,omitempty"`
	VLANSubnet string                     `json:"vlanSubnet,omitempty"`
	VirtualIP  string                     `json:"virtualIp,omitempty"`
	VLANPeers  []PeerInfo                 `json:"vlanPeers,omitempty"`
	Token      string                     `json:"token,omitempty"`
	Peers      []PeerInfo                 `json:"peers,omitempty"`
	Peer       *PeerInfo                  `json:"peer,omitempty"`
	From       string                     `json:"from,omitempty"`
	To         string                     `json:"to,omitempty"`
	SDP        *webrtc.SessionDescription `json:"sdp,omitempty"`
	Candidate  *webrtc.ICECandidateInit   `json:"candidate,omitempty"`
	Message    string                     `json:"message,omitempty"`
	Reason     string                     `json:"reason,omitempty"`
}

type credentials struct {
	Version    int                `json:"v"`
	ICEServers []webrtc.ICEServer `json:"iceServers"`
	TTL        int                `json:"ttl"`
}
