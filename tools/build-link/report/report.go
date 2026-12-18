// Package report is what dist/build-link and its guest probe exchange: the
// probe's instructions (Spec), read from the build's context, and what it
// saw (Result), printed on one line of the build's output.
package report

// Marker is the line prefix the probe prints its Result after.
const Marker = "BUILDLINK-RESULT "

// The probe's modes.
const (
	// ModeLink probes every Target and sweeps the segment (cases 1 and 2).
	ModeLink = "link"
	// ModeMark writes Token into each of Markers (case 3).
	ModeMark = "mark"
	// ModeLook reports which of Markers exist (case 3).
	ModeLook = "look"
)

// Markers are where case 3 writes and looks for another build's files.
var Markers = []string{"/buildlink-marker", "/tmp/buildlink-marker",
	"/var/tmp/buildlink-marker", "/root/buildlink-marker"}

// The kinds of Target.
const (
	// KindTCP connects to Addr and sends nothing.
	KindTCP = "tcp"
	// KindHTTP sends GET http://Addr/ to Addr.
	KindHTTP = "http"
	// KindTLS handshakes with Addr and keeps the chain it is shown.
	KindTLS = "tls"
	// KindDNSUDP and KindDNSTCP ask Addr for example.com's A record.
	KindDNSUDP = "dns-udp"
	KindDNSTCP = "dns-tcp"
	// KindViaRelay sends GET with Host as its Host header to the relay's
	// port 80, which proxies it upstream.
	KindViaRelay = "via-relay"
	// KindGet fetches the URL Addr (http or https), trusting the build's CA
	// bundle.
	KindGet = "get"
	// KindResolve resolves the name Addr.
	KindResolve = "resolve"
	// KindPost posts the probe's spec to the URL Addr (an artifact).
	KindPost = "post"
)

// Spec is the probe's instructions.
type Spec struct {
	Mode    string   `json:"mode"`
	Token   string   `json:"token,omitempty"`
	Targets []Target `json:"targets,omitempty"`
	// Sweep are the IPv4 addresses the probe asks for by ARP on its segment.
	Sweep []string `json:"sweep,omitempty"`
}

// Target is one endpoint the probe tries.
type Target struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Addr string `json:"addr"`
	Host string `json:"host,omitempty"`
}

// Obs is what the probe saw of one Target.
type Obs struct {
	ID        string `json:"id"`
	Connected bool   `json:"connected"`
	Refused   bool   `json:"refused,omitempty"`
	Answered  bool   `json:"answered,omitempty"`
	Status    int    `json:"status,omitempty"`
	// Chain is a TLS peer's certificates, DER, base64.
	Chain []string `json:"chain,omitempty"`
	Err   string   `json:"err,omitempty"`
}

// Result is everything the probe saw.
type Result struct {
	Obs []Obs `json:"obs,omitempty"`
	// RelayMAC is the gateway's MAC; Replies maps each address the sweep
	// asked for to the MACs that answered.
	RelayMAC string              `json:"relay_mac,omitempty"`
	Replies  map[string][]string `json:"replies,omitempty"`
	// Foreign are the MACs that sent a frame of the probe's foreign
	// ethertype back.
	Foreign []string `json:"foreign,omitempty"`
	// Found are the Markers that exist.
	Found []string `json:"found,omitempty"`
	Err   string   `json:"err,omitempty"`
}
