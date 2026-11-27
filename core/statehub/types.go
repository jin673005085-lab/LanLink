package statehub

import "lanlink/core/service/portforward"

type Settings struct {
	SignalDomain    string   `json:"signalDomain"`
	IPv4Only        bool     `json:"ipv4Only"`
	ICEPort         int      `json:"icePort"`
	TCPPublicIPv4   string   `json:"tcpPublicIpv4"`
	ProxyPort       int      `json:"proxyPort"`
	STUN            []string `json:"stun"`
	Strategy        string   `json:"strategy"`
	TURN            bool     `json:"turn"`
	VLAN            bool     `json:"vlan"`
	VLANNoiseFilter bool     `json:"vlanNoiseFilter"`
}

type Peer struct {
	ID        string   `json:"id"`
	VirtualIP string   `json:"virtualIp"`
	Name      string   `json:"name"`
	Role      string   `json:"role"`
	Status    string   `json:"status"`
	Conn      *string  `json:"conn"`
	RTTMS     *float64 `json:"rttMs"`
	Up        *float64 `json:"up"`
	Down      *float64 `json:"down"`
	Loss      *float64 `json:"loss"`
}

type ServiceProbe struct {
	OK    *bool    `json:"ok"`
	RTTMS *float64 `json:"rttMs"`
}
type Services struct {
	Signal ServiceProbe `json:"signal"`
	STUN   ServiceProbe `json:"stun"`
	TURN   ServiceProbe `json:"turn"`
}
type Diagnosis struct {
	NATType     *string  `json:"natType"`
	Services    Services `json:"services"`
	Suggestions []string `json:"suggestions"`
}
type Identity struct {
	PublicIP *string `json:"publicIp"`
	Country  *string `json:"country"`
	Org      *string `json:"org"`
	NATType  *string `json:"natType"`
	LANIP    *string `json:"lanIp"`
	Quality  *string `json:"quality"`
}
type RoomSnapshot struct {
	Code      string `json:"code"`
	Role      string `json:"role"`
	VirtualIP string `json:"virtualIp"`
	Members   []Peer `json:"members"`
}
type Traffic struct {
	UpBPS     *float64 `json:"upBps"`
	DownBPS   *float64 `json:"downBps"`
	UpPeak    *float64 `json:"upPeak"`
	DownPeak  *float64 `json:"downPeak"`
	UpTotal   *float64 `json:"upTotal"`
	DownTotal *float64 `json:"downTotal"`
}
type Tunnel struct {
	ID         string   `json:"id"`
	Proto      string   `json:"proto"`
	LocalPort  int      `json:"localPort"`
	TargetPort int      `json:"targetPort"`
	Peer       string   `json:"peer"`
	Conn       *string  `json:"conn"`
	RTT        *float64 `json:"rtt"`
	Up         *float64 `json:"up"`
	Down       *float64 `json:"down"`
	Enabled    bool     `json:"enabled"`
}
type Discovery struct {
	Enabled  bool                `json:"enabled"`
	Detected []portforward.World `json:"detected"`
}
type Resource struct {
	AppMemMB  *float64 `json:"appMemMB"`
	CoreMemMB *float64 `json:"coreMemMB"`
}
type VLANMember struct {
	ID    string   `json:"id"`
	IP    string   `json:"ip"`
	RTTMS *float64 `json:"rttMs"`
	Loss  *float64 `json:"loss"`
}

type VLAN struct {
	Enabled   bool         `json:"enabled"`
	IfaceName string       `json:"ifaceName"`
	MyIP      string       `json:"myIp"`
	Subnet    string       `json:"subnet"`
	Members   []VLANMember `json:"members"`
}

type Snapshot struct {
	Status       string       `json:"status"`
	FailReason   string       `json:"failReason"`
	UptimeSec    int64        `json:"uptimeSec"`
	Me           Identity     `json:"me"`
	Room         RoomSnapshot `json:"room"`
	Traffic      Traffic      `json:"traffic"`
	Services     Services     `json:"services"`
	Tunnels      []Tunnel     `json:"tunnels"`
	LANDiscovery Discovery    `json:"lanDiscovery"`
	Resource     Resource     `json:"resource"`
	VLAN         VLAN         `json:"vlan"`
	SelfID       *string      `json:"selfId"`
	HostID       *string      `json:"hostId"`
}

type Record struct {
	ID     string `json:"id"`
	Time   string `json:"time"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

type Records struct {
	Events []Record `json:"events"`
	Logs   []Record `json:"logs"`
}
