package backup

import (
	"fmt"
	"strings"
)

// The certificate of a server gets newer on the server itself, by the renewal of XrayKeeper or by
// certbot. An old copy from a backup can be about to end, and certbot would not notice. So a restore
// keeps the directory of the server, with the key, the certificate and the state of the renewal,
// when its certificate works and is valid longer than the one of the backup.
//
// certificate_end prints when the certificate of a directory ends in seconds since 1970, or 0 when
// there is none, or its key is another one. Without openssl any certificate counts the same, so the
// one of the server stays only if the backup has none.
const certificateEndFunction = `certificate_end() {
  if ! command -v openssl >/dev/null; then if sudo test -s "$1/fullchain.pem"; then echo 1; else echo 0; fi; return 0; fi
  public=$(sudo openssl x509 -noout -pubkey -in "$1/fullchain.pem" 2>/dev/null) || public=""
  private=$(sudo openssl pkey -pubout -in "$1/privkey.pem" 2>/dev/null) || private=""
  if [ -z "$public" ] || [ "$public" != "$private" ]; then echo 0; return 0; fi
  end=$(sudo openssl x509 -noout -enddate -in "$1/fullchain.pem" 2>/dev/null) || end=""
  date -d "${end#notAfter=}" +%%s 2>/dev/null || echo 0
}
`

// certificateNotes explains what the restore script printed about the certificate.
func certificateNotes(output, server string) []string {
	var notes []string
	lines := "\n" + output
	if strings.Contains(lines, "\nCERTIFICATE_KEPT\n") {
		notes = append(notes, "the server keeps its TLS certificate, because it is valid longer than the one of the backup")
	}
	if strings.Contains(lines, "\nCERTIFICATE_NOT_RENEWED\n") {
		notes = append(notes, fmt.Sprintf("the restored version does not renew the TLS certificate; run `xraykeeper deploy %s` to start the renewal again", server))
	}
	return notes
}
