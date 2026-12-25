package deploy

import (
	"fmt"
	"regexp"
	"strings"

	"xraykeeper/internal/logx"
	"xraykeeper/internal/ssh"
)

// maxXrayOutput bounds what an error repeats. Xray prints the reason last.
const maxXrayOutput = 800

// Xray repeats a wrong key in its message.
var xrayKeyValue = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)

// WithXrayOutput adds what Xray printed about a configuration that it refused. Xray writes it to
// the standard output, which an SSH error does not include.
func WithXrayOutput(err error, res ssh.Result) error {
	out := xrayKeyValue.ReplaceAllString(logx.Sanitize(res.Stdout), "[redacted]")
	out = strings.Join(strings.Fields(out), " ")
	if out == "" {
		return err
	}
	if runes := []rune(out); len(runes) > maxXrayOutput {
		out = "..." + string(runes[len(runes)-maxXrayOutput:])
	}
	return fmt.Errorf("%w; Xray says: %s", err, out)
}
