package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrintSubscriptionAccess(t *testing.T) {
	code := "OT1:https://sub.example.test#" + strings.Repeat("A", 43)
	var out bytes.Buffer
	app := &App{writer: &out, sharedContent: code}
	png := filepath.Join(t.TempDir(), "code.png")
	if err := app.printSubscriptionAccess("code", subscriptionShareOptions{qr: true, qrFile: png}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "\n"+code+"\n") {
		t.Fatal("setup code is not printed on its own line")
	}
	if !strings.Contains(text, `including "OT1:"`) || !strings.Contains(text, "30 minutes") {
		t.Fatal("setup code hint is missing")
	}
	if !strings.ContainsAny(text, "█▀▄") {
		t.Fatal("terminal QR code is missing")
	}
	info, err := os.Stat(png)
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() == 0 {
		t.Fatalf("QR file: %v, %v", info, err)
	}

	out.Reset()
	app.sharedContent = "https://sub.example.test/sub/0123456789abcdef0123456789abcdef/token"
	if err := app.printSubscriptionAccess("link", subscriptionShareOptions{}); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out.String(), "█▀▄") || strings.Contains(out.String(), "Scan the QR code") || !strings.Contains(out.String(), "Keep it private") {
		t.Fatalf("link output without QR:\n%s", out.String())
	}
}
