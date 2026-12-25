// Package realitytarget checks whether a site can serve as the REALITY target of a server.
// A site is looked at from two ends: from this computer, whose network may block it, and from
// the server, which connects to it for every new client. The checks change nothing.
package realitytarget

import (
	"cmp"
	"fmt"
	"net"
	"slices"
	"strings"

	"xraykeeper/internal/defaults"
)

// Target is a site and the name that clients put into the TLS handshake.
type Target struct {
	Address    string `json:"target"`
	ServerName string `json:"server_name"`
}

type Status string

const (
	StatusOK         Status = "ok"
	StatusWarning    Status = "warning"
	StatusProblem    Status = "problem"
	StatusNotChecked Status = "not_checked"
)

// Names of the checks in a report.
const (
	CheckConnection  = "connection"
	CheckTLS         = "tls_1_3"
	CheckKeyExchange = "key_exchange"
	CheckHTTP2       = "http2"
	CheckCertificate = "certificate"
	CheckRedirect    = "redirect"
	CheckCDN         = "cdn"
)

type Check struct {
	Name    string `json:"name"`
	Status  Status `json:"status"`
	Message string `json:"message"`
}

// View is what one end sees. PostQuantum and HandshakeMS are absent when they are not known.
type View struct {
	Status      Status  `json:"status"`
	PostQuantum *bool   `json:"post_quantum,omitempty"`
	HandshakeMS *int    `json:"handshake_ms,omitempty"`
	Checks      []Check `json:"checks"`
}

// Result joins both ends. Its status is ok only when both have looked and found no problem.
type Result struct {
	Target
	Status   Status `json:"status"`
	Computer View   `json:"from_computer"`
	Server   View   `json:"from_server"`
}

func NewResult(target Target, computer, server View) Result {
	return Result{Target: target, Status: worst(computer.Status, server.Status), Computer: computer, Server: server}
}

// NotChecked is the view of an end that could not look at the target.
func NotChecked(reason string) View {
	return View{Status: StatusNotChecked, Checks: []Check{{Name: CheckConnection, Status: StatusNotChecked, Message: reason}}}
}

// Findings returns the checks that need attention.
func (v View) Findings() []Check {
	var out []Check
	for _, check := range v.Checks {
		if check.Status == StatusProblem || check.Status == StatusWarning {
			out = append(out, check)
		}
	}
	return out
}

func rank(status Status) int {
	return slices.Index([]Status{StatusOK, StatusWarning, StatusNotChecked, StatusProblem}, status)
}

func worst(statuses ...Status) Status {
	return slices.MaxFunc(statuses, func(a, b Status) int { return cmp.Compare(rank(a), rank(b)) })
}

// Candidates are sites to suggest. Each is the site of a large international company: visitors
// from any country are normal there, and the fallback traffic of a server is nothing for it.
// They run on their own network or on one that serves only its paying customers, which has
// nodes near most servers. Left out on purpose: sites of banks, authorities, hospitals and
// volunteer projects, and sites behind a CDN that anybody can join, because strangers could
// reach their own sites through the server. A candidate is suggested only after a live check.
var Candidates = []Target{
	{defaults.DefaultRealityTarget, defaults.DefaultRealityServerName},
	{"www.microsoft.com:443", "www.microsoft.com"},
	{"www.samsung.com:443", "www.samsung.com"},
	{"www.lenovo.com:443", "www.lenovo.com"},
	{"www.sap.com:443", "www.sap.com"},
	{"www.cisco.com:443", "www.cisco.com"},
	{"www.dell.com:443", "www.dell.com"},
	{"www.bosch.com:443", "www.bosch.com"},
}

// Rank orders results: working from both ends first, then with a warning, then the rest. Equal
// ones are ordered by the handshake time from the server, because a near site looks natural.
func Rank(results []Result) []Result {
	out := slices.Clone(results)
	slices.SortStableFunc(out, func(a, b Result) int {
		if order := cmp.Compare(rank(a.Status), rank(b.Status)); order != 0 {
			return order
		}
		switch x, y := a.Server.HandshakeMS, b.Server.HandshakeMS; {
		case x != nil && y != nil:
			return cmp.Compare(*x, *y)
		case x != nil:
			return -1
		case y != nil:
			return 1
		}
		return 0
	})
	return out
}

// Suggest returns the best of the ranked results. Only a site that both ends have checked
// without a remark is suggested, and at least one of them must have seen what is in front of it.
func Suggest(ranked []Result) (Result, bool) {
	for _, result := range ranked {
		if result.Status == StatusOK && (result.Computer.status(CheckCDN) == StatusOK || result.Server.status(CheckCDN) == StatusOK) {
			return result, true
		}
	}
	return Result{}, false
}

func (v View) status(name string) Status {
	for _, check := range v.Checks {
		if check.Name == name {
			return check.Status
		}
	}
	return StatusNotChecked
}

// Reason explains a suggestion to the operator.
func Reason(result Result) string {
	speed := "It answers the server"
	if ms := result.Server.HandshakeMS; ms != nil {
		speed = fmt.Sprintf("It answers the server in %d ms, the best time of the checked sites without remarks,", *ms)
	}
	return speed + " and it opens from this computer too. It is a large site with visitors from many countries, and no CDN that anybody can join was seen in front of it, so strangers cannot use the server as a relay to their own sites."
}

// facts are the raw observations of one end; evaluate gives them a meaning.
type facts struct {
	notChecked  string // why nothing is known
	unreachable string // why there is no TCP connection
	handshake   string // why the TLS handshake failed
	tls         string // negotiated version, such as TLSv1.3
	group       string // negotiated key exchange group
	http2       bool
	certificate string // what is wrong with the certificate
	certUnknown string // why the certificate was not verified
	pqUnknown   bool   // this end cannot offer the post-quantum group
	handshakeMS *int
	http        *httpFacts
}

type httpFacts struct {
	redirect string // host that the front page redirects to
	cdn      string
	open     bool // anybody can put a site behind this CDN
}

func evaluate(target Target, f facts) View {
	if f.notChecked != "" {
		return NotChecked(f.notChecked)
	}
	if f.unreachable != "" {
		return View{Status: StatusProblem, Checks: []Check{{CheckConnection, StatusProblem, f.unreachable}}}
	}
	if f.handshake != "" {
		return View{Status: StatusProblem, Checks: []Check{{CheckConnection, StatusOK, "the site answers"}, {CheckTLS, StatusProblem, f.handshake}}}
	}
	view := View{HandshakeMS: f.handshakeMS, Checks: []Check{{CheckConnection, StatusOK, "the site answers"}}}
	add := func(name string, status Status, message string) {
		view.Checks = append(view.Checks, Check{name, status, message})
	}

	if f.tls == "TLSv1.3" {
		add(CheckTLS, StatusOK, "version 1.3")
	} else {
		add(CheckTLS, StatusProblem, "the site offers only "+cmp.Or(f.tls, "an unknown TLS version")+"; REALITY needs TLS 1.3")
	}

	// The server answers a client with the key exchange group of the site. Xray accepts X25519
	// and X25519MLKEM768 there. Only the client must send a post-quantum key, not the site.
	postQuantum := f.group == "X25519MLKEM768"
	if !f.pqUnknown || postQuantum {
		view.PostQuantum = &postQuantum
	}
	switch {
	case f.tls != "TLSv1.3":
		add(CheckKeyExchange, StatusNotChecked, "it matters only with TLS 1.3")
	case postQuantum:
		add(CheckKeyExchange, StatusOK, "X25519MLKEM768 (post-quantum)")
	case f.group == "X25519" && f.pqUnknown:
		add(CheckKeyExchange, StatusOK, "X25519; X25519MLKEM768 was not checked and is not required")
	case f.group == "X25519":
		add(CheckKeyExchange, StatusOK, "X25519; the site has no X25519MLKEM768, which is not required")
	case f.group == "":
		add(CheckKeyExchange, StatusNotChecked, "the key exchange group is not known")
	default:
		add(CheckKeyExchange, StatusProblem, "the site chooses "+f.group+"; REALITY needs X25519")
	}

	if f.http2 {
		add(CheckHTTP2, StatusOK, "offered")
	} else {
		add(CheckHTTP2, StatusWarning, "no HTTP/2, which browsers and large sites normally use; the server stands out")
	}

	switch {
	case f.certificate != "":
		add(CheckCertificate, StatusProblem, f.certificate)
	case f.certUnknown != "":
		add(CheckCertificate, StatusNotChecked, f.certUnknown)
	default:
		add(CheckCertificate, StatusOK, "valid for "+target.ServerName)
	}

	statuses := make([]Status, 0, len(view.Checks)+2)
	for _, check := range view.Checks {
		statuses = append(statuses, check.Status)
	}
	// The front page is a hint, so a page that could not be read does not spoil the result.
	if f.http == nil {
		add(CheckRedirect, StatusNotChecked, "the front page was not read")
		add(CheckCDN, StatusNotChecked, "the front page was not read")
	} else {
		if f.http.redirect == "" || strings.EqualFold(f.http.redirect, target.ServerName) {
			add(CheckRedirect, StatusOK, "no redirect to another site")
		} else {
			add(CheckRedirect, StatusWarning, "the front page redirects to "+f.http.redirect+"; a visitor of the server lands there")
			statuses = append(statuses, StatusWarning)
		}
		switch {
		case f.http.cdn == "":
			add(CheckCDN, StatusOK, "no shared CDN seen")
		case f.http.open:
			add(CheckCDN, StatusWarning, "behind "+f.http.cdn+", where anybody can put a site; strangers can use the server as a relay to it")
			statuses = append(statuses, StatusWarning)
		default:
			add(CheckCDN, StatusOK, "behind "+f.http.cdn+", which serves only its paying customers")
		}
	}
	view.Status = worst(statuses...)
	return view
}

// cdnOf reads the CDN from the headers of a response.
func cdnOf(get func(string) string) (name string, open bool) {
	has := func(header, text string) bool { return strings.Contains(strings.ToLower(get(header)), text) }
	switch {
	case has("Server", "akamai"), has("C-Via", "akamai"), has("Server-Timing", "ak_p"), get("X-Akamai-Transformed") != "", get("X-Akamai-Rtt") != "":
		return "Akamai", false
	case has("Server", "cloudflare"), get("Cf-Ray") != "":
		return "Cloudflare", true
	case has("Server", "cloudfront"), get("X-Amz-Cf-Id") != "":
		return "Amazon CloudFront", true
	case has("X-Served-By", "cache-"):
		return "Fastly", true
	case has("Server", "vercel"), get("X-Vercel-Id") != "":
		return "Vercel", true
	}
	return "", false
}

func hostPort(address string) (string, string) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address, "443"
	}
	return host, port
}
