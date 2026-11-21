package vlan

const InterfaceName = "LanLink"

type Diagnosis struct {
	IfaceName string       `json:"ifaceName"`
	Exists    bool         `json:"exists"`
	IPs       []string     `json:"ips"`
	Routes    []string     `json:"routes"`
	Firewall  string       `json:"firewall"`
	Members   []MemberPing `json:"members"`
	Error     string       `json:"error"`
}

type MemberPing struct {
	ID    string   `json:"id"`
	IP    string   `json:"ip"`
	RTTMS *float64 `json:"rttMs"`
	Loss  *float64 `json:"loss"`
	Error string   `json:"error"`
}
