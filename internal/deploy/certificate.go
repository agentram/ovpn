package deploy

import (
	"fmt"
	"strings"
)

const (
	// RemoteCertDir holds the certificate of the TLS profile, from the Ansible role or from
	// `xraykeeper server certificate`.
	RemoteCertDir = RemoteDir + "/certs"
	// RemoteSiteDir holds the page that visitors of the domain see.
	RemoteSiteDir = RemoteDir + "/camouflage-site"
	// CertificateContainer renews the certificate.
	CertificateContainer = "xraykeeper-certificate"
)

// The service uses the network of the host, so port 80 is open only during a renewal, and a
// program that takes the port later cannot stop a deploy. It may bind this port and nothing else;
// its group is the one that Xray reads the key with.
var certificateService = fmt.Sprintf(`  %[1]s:
    image: ${XRAYKEEPER_AGENT_IMAGE}
    container_name: %[1]s
    restart: unless-stopped
    command: ["/usr/local/bin/xraykeeper-agent", "certificate", "renew", "--dir", "/srv/certs"]
    network_mode: host
    user: "0:%[2]d"
    read_only: true
    cap_drop:
      - ALL
    cap_add:
      - NET_BIND_SERVICE
    security_opt:
      - no-new-privileges:true
    volumes:
      - ./agent/xraykeeper-agent:/usr/local/bin/xraykeeper-agent:ro
      - ${XRAYKEEPER_TLS_SELFSNI_CERT_DIR:-%[3]s}:/srv/certs
    logging:
      driver: json-file
      options:
        max-size: "5m"
        max-file: "3"

`, CertificateContainer, XrayRuntimeGID, RemoteCertDir)

func injectCertificateRenewal(compose []byte) []byte {
	marker := "  # XRAYKEEPER_CAMOUFLAGE_WEB_SERVICE\n"
	return []byte(strings.Replace(string(compose), marker, certificateService+marker, 1))
}

// watchCertificate lets the agent report the end of the certificate, for the alerts. It mounts the
// directory: a mount of the file alone would keep showing the certificate from before a renewal.
func watchCertificate(compose []byte) []byte {
	return []byte(strings.NewReplacer(
		`"--cert-file", "${XRAYKEEPER_AGENT_CERT_FILE:-}"`, `"--cert-file", "/etc/xraykeeper-certs/fullchain.pem"`,
		"${XRAYKEEPER_CERT_FULLCHAIN_PATH:-/dev/null}:${XRAYKEEPER_AGENT_CERT_FILE:-/tmp/xraykeeper-agent-cert.pem}:ro",
		"${XRAYKEEPER_TLS_SELFSNI_CERT_DIR:-"+RemoteCertDir+"}:/etc/xraykeeper-certs:ro",
	).Replace(string(compose)))
}
