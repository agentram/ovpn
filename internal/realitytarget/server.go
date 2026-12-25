package realitytarget

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// serverPrelude defines the check of one target with the openssl of the server, and curl for the
// front page. It writes nothing on the server. OpenSSL before 3.5 has no post-quantum groups.
const serverPrelude = `ca=0; for f in /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/cert.pem; do if [ -s "$f" ]; then ca=1; fi; done
limit=''; if command -v timeout >/dev/null 2>&1; then limit='timeout 8'; fi
groups='X25519:P-256:P-384'; pq=0
if openssl list -kem-algorithms 2>/dev/null | grep -q X25519MLKEM768; then groups='*X25519MLKEM768:*X25519:P-256:P-384'; pq=1; fi
check_tls() {
  if ! command -v openssl >/dev/null 2>&1; then echo openssl=missing; return; fi
  out=$($limit openssl s_client -connect "$1" -servername "$2" -verify_hostname "$2" -alpn h2,http/1.1 -groups "$groups" </dev/null 2>&1)
  echo "exit=$?"; echo "ca=$ca"; echo "pq=$pq"
  printf '%s\n' "$out" | grep -E '^(CONNECTED|New, |Server Temp Key|Peer Temp Key|Negotiated TLS1.3 group|ALPN protocol)|Verify return code|errno|[Ee]rror' | cut -c1-200 | head -n 20
}
check_page() {
  if ! command -v curl >/dev/null 2>&1; then return; fi
  curl -sI --max-time 8 --connect-to "$2:$3:$1" -w 'http_code=%{http_code}\nredirect=%{redirect_url}\ntime_connect=%{time_connect}\ntime_appconnect=%{time_appconnect}\n' "https://$2:$3/" 2>/dev/null |
    tr -d '\r' | grep -iE '^(server|via|c-via|cf-ray|x-amz-cf-id|x-served-by|x-vercel-id|x-akamai-transformed|x-akamai-rtt|server-timing|http_code|redirect|time_connect|time_appconnect)[:=]' | cut -c1-300 | head -n 30
}
`

// ServerScript returns a read-only shell script that checks the targets on a server at the same
// time. Without the front page a check is one TLS handshake.
func ServerScript(targets []Target, frontPage bool) string {
	var b strings.Builder
	b.WriteString(serverPrelude)
	for i, target := range targets {
		_, port := hostPort(target.Address)
		address, name := quote(target.Address), quote(target.ServerName)
		run := fmt.Sprintf("check_tls %s %s", address, name)
		if frontPage {
			run += fmt.Sprintf("; check_page %s %s %s", address, name, quote(port))
		}
		// Lines carry the number of the target, because the checks print at the same time.
		fmt.Fprintf(&b, "{ %s; } 2>/dev/null | sed 's/^/%d|/' &\n", run, i)
	}
	b.WriteString("wait\n")
	return b.String()
}

func quote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// ParseServer reads the output of ServerScript. What is missing there is not checked, never ok.
func ParseServer(targets []Target, output string) []View {
	lines := make([][]string, len(targets))
	for line := range strings.Lines(output) {
		number, text, found := strings.Cut(strings.TrimSpace(line), "|")
		if i, err := strconv.Atoi(number); found && err == nil && i >= 0 && i < len(targets) {
			lines[i] = append(lines[i], text)
		}
	}
	views := make([]View, len(targets))
	for i, target := range targets {
		views[i] = evaluate(target, parseFacts(lines[i]))
	}
	return views
}

var (
	cipherLine = regexp.MustCompile(`^New, ([^,]+), Cipher is (\S+)`)
	verifyLine = regexp.MustCompile(`Verify return code: (\d+)`)
	groupLine  = regexp.MustCompile(`^(?:Negotiated TLS1\.3 group|Server Temp Key|Peer Temp Key): (.+)$`)
)

func parseFacts(lines []string) facts {
	values, headers := map[string]string{}, map[string]string{}
	connected, noRoute, verify := false, false, ""
	f := facts{pqUnknown: true}
	for _, line := range lines {
		if match := cipherLine.FindStringSubmatch(line); match != nil {
			if match[2] != "(NONE)" {
				f.tls = match[1]
			}
			continue
		}
		if match := verifyLine.FindStringSubmatch(line); match != nil {
			if verify == "" {
				verify = match[1]
			}
			continue
		}
		if match := groupLine.FindStringSubmatch(line); match != nil {
			f.group = opensslGroup(match[1])
			continue
		}
		switch {
		case strings.HasPrefix(line, "CONNECTED"):
			connected = true
		case strings.HasPrefix(line, "ALPN protocol: "):
			f.http2 = strings.TrimPrefix(line, "ALPN protocol: ") == "h2"
		case strings.HasPrefix(line, "connect:") || strings.Contains(line, "BIO_connect") || strings.Contains(line, "BIO_lookup") || strings.Contains(line, "getaddrinfo"):
			noRoute = true
		default:
			end := strings.IndexAny(line, ":=")
			if end <= 0 {
				continue
			}
			key, value := strings.ToLower(line[:end]), strings.TrimSpace(line[end+1:])
			if line[end] == '=' {
				values[key] = value
			} else if headers[key] == "" {
				headers[key] = value
			} else {
				headers[key] += ", " + value
			}
		}
	}
	f.pqUnknown = values["pq"] != "1"
	switch {
	case values["openssl"] == "missing":
		return facts{notChecked: "openssl is not installed on the server"}
	case values["exit"] == "":
		return facts{notChecked: "the server did not return a result"}
	case f.tls != "":
	case connected && values["exit"] == "124":
		return facts{handshake: "the TLS handshake got no answer"}
	case connected:
		return facts{handshake: "the TLS handshake failed"}
	case values["exit"] == "124":
		return facts{unreachable: "no answer in time"}
	case noRoute:
		return facts{unreachable: "the site cannot be reached"}
	default:
		return facts{notChecked: "the openssl of the server cannot run this check"}
	}
	switch verify {
	case "0":
	case "":
		f.certUnknown = "openssl did not report the certificate"
	case "62":
		f.certificate = "the certificate is not valid for this name"
	case "9", "10":
		f.certificate = "the certificate has expired or is not valid yet"
	case "2", "19", "20", "21":
		if values["ca"] != "1" {
			f.certUnknown = "the server has no list of certificate authorities"
			break
		}
		fallthrough
	default:
		f.certificate = "the certificate is not trusted"
	}
	if code := values["http_code"]; code != "" && code != "000" {
		f.http = &httpFacts{redirect: redirectHost(values["redirect"])}
		f.http.cdn, f.http.open = cdnOf(func(name string) string { return headers[strings.ToLower(name)] })
		connect, errConnect := strconv.ParseFloat(values["time_connect"], 64)
		appconnect, errApp := strconv.ParseFloat(values["time_appconnect"], 64)
		if errConnect == nil && errApp == nil && appconnect > connect {
			ms := int(math.Round((appconnect - connect) * 1000))
			f.handshakeMS = &ms
		}
	}
	return f
}

func redirectHost(raw string) string {
	if location, err := url.Parse(raw); err == nil {
		return location.Hostname()
	}
	return ""
}

// opensslGroup turns names like "ECDH, prime256v1, 256 bits" into the usual one.
func opensslGroup(value string) string {
	for _, known := range []struct{ text, name string }{
		{"X25519MLKEM768", "X25519MLKEM768"}, {"X25519", "X25519"},
		{"prime256v1", "P-256"}, {"secp256r1", "P-256"}, {"secp384r1", "P-384"},
	} {
		if strings.Contains(value, known.text) {
			return known.name
		}
	}
	return strings.TrimSpace(value)
}
