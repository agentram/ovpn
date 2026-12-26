package subscription

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// PublicOriginEnv tells the delivery program on a server its public address. It is a variable
// and not a flag: a program that does not know it still starts.
const PublicOriginEnv = "XRAYKEEPER_DELIVERY_PUBLIC_URL"

// ParsePublicOrigin accepts https://name or https://name:port and returns it in lower case.
func ParsePublicOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.Trim(u.Path, "/") != "" || strings.ContainsAny(raw, "?#") || !validHost(u.Host) {
		return "", errors.New("the public address must look like https://sub.example.net or https://sub.example.net:8443")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

var hostLabel = regexp.MustCompile(`^[a-zA-Z0-9_]([a-zA-Z0-9_-]{0,61}[a-zA-Z0-9_])?$`)

// validHost checks a name or an IP address with an optional port, as in a Host header.
func validHost(host string) bool {
	name, port := host, ""
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.HasSuffix(host, "]") {
		name, port = host[:i], host[i+1:]
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
			return false
		}
	}
	if inner, ok := strings.CutPrefix(name, "["); ok {
		inner, ok = strings.CutSuffix(inner, "]")
		ip, err := netip.ParseAddr(inner)
		return ok && err == nil && ip.Is6() && ip.Zone() == ""
	}
	if ip, err := netip.ParseAddr(name); err == nil {
		return ip.Is4()
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	// Browsers read a name that ends with a number as an IPv4 address.
	_, err := strconv.ParseUint(labels[len(labels)-1], 0, 64)
	return len(name) <= 253 && err != nil
}

// publicOrigin is the address for the link, the QR code and the buttons of the page. The operator's
// setting comes first. Without it the service trusts the name of its own TLS connection, or what a
// proxy in front passed on. It is empty when neither is known: the page then says to copy the
// address from the browser.
func (h *Handler) publicOrigin(r *http.Request) string {
	if h.origin != "" {
		return h.origin
	}
	if !validHost(r.Host) {
		return ""
	}
	name := (&url.URL{Host: r.Host}).Hostname()
	ip, err := netip.ParseAddr(name)
	if r.TLS != nil {
		// Browsers send the server name for every address that is not an IP address.
		if r.TLS.ServerName != "" && !strings.EqualFold(r.TLS.ServerName, name) || r.TLS.ServerName == "" && err != nil {
			return ""
		}
	} else if err == nil && (ip.Unmap().IsLoopback() || ip.Unmap().IsUnspecified()) || strings.EqualFold(name, "localhost") {
		return ""
	}
	return "https://" + strings.ToLower(r.Host)
}
