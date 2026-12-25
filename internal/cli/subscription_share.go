package cli

import (
	"fmt"
	"path/filepath"
)

type subscriptionShareOptions struct {
	qr     bool
	qrFile string
}

// printSubscriptionAccess shows the issued setup code or link with a QR code. A copied link
// often loses the "OT1:" prefix of a setup code, so scanning is the default way to share it.
func (a *App) printSubscriptionAccess(format string, opts subscriptionShareOptions) error {
	content := a.sharedContent
	if content == "" {
		return nil
	}
	out := a.output()
	if format == "link" {
		fmt.Fprintln(out, "Subscription link for XrayKeeper Tunnel and clients that accept a Base64 list of VLESS links. Keep it private.")
		if opts.qr {
			fmt.Fprintln(out, "Scan the QR code, or copy the whole link into Add subscription.")
		}
	} else {
		fmt.Fprintln(out, "Setup code for XrayKeeper Tunnel: activates one device and expires in 30 minutes.")
		if opts.qr {
			fmt.Fprintln(out, "Scan the QR code in XrayKeeper Tunnel, or copy the whole line including \"OT1:\" into Enter code.")
		}
	}
	if opts.qr {
		qr, err := renderTerminalQRCode(content)
		if err != nil {
			return err
		}
		fmt.Fprint(out, qr)
	}
	fmt.Fprintln(out, content)
	if opts.qrFile != "" {
		if err := writeQRCodePNG(content, opts.qrFile); err != nil {
			return err
		}
		fmt.Fprintf(out, "QR saved: %s\n", filepath.Clean(opts.qrFile))
	}
	return nil
}
