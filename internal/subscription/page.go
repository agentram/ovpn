package subscription

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
)

// The page is made on request by the delivery program: only the request holds the token, so the
// link, its QR code and the buttons cannot be prepared by the publisher.

//go:embed page.html
var pageHTML string

//go:embed page.css
var pageCSS string

var pageTemplate = template.Must(template.New("page").Parse(pageHTML))

// pagePolicy allows the one style sheet inside the page and small inline pictures. The page has no
// scripts and loads nothing.
var pagePolicy = func() string {
	sum := sha256.Sum256([]byte(pageCSS))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}()

type pageApp struct {
	Name string
	// Open starts the app with this subscription. Empty when the app has no such address.
	Open    template.URL
	Install string
}

type pageData struct {
	Text       pageText
	CSS        template.HTML
	Title      string
	State      string
	StateText  string
	StateHint  string
	Until      string
	Left       string
	LeftNote   string
	LeftShare  int
	ShowUsage  bool
	Info       Info
	Names      []string
	Link       string
	MihomoLink string
	XrayLink   string
	QRSize     int
	QRPath     string
	Here       pageList
	Other      pageList
}

// pageList is a list of apps for the template, with the words that it needs.
type pageList struct {
	Text pageText
	Apps []pageApp
}

// servePage answers a browser. It returns false when the subscription has nothing to show, so the
// answer stays the one that apps get.
func (h *Handler) servePage(w http.ResponseWriter, r *http.Request, bundle Bundle) bool {
	now := h.now()
	entries := bundle.LinkEntries()
	_, err := Encode(entries, now, formatList)
	if err != nil && bundle.ManagedKey == "" {
		return false
	}
	text := pageLanguage(r.Header.Get("Accept-Language"))
	data := pageData{Text: text, CSS: template.HTML("<style>" + pageCSS + "</style>"), Title: bundle.Title, // #nosec G203 -- embedded style sheet
		State: "on", StateText: text.On, StateHint: text.OnHint, Info: bundle.info()}
	if data.Title == "xraykeeper" {
		data.Title = "XrayKeeper"
	}
	status := http.StatusOK
	if bundle.Disabled {
		status, data.State, data.StateText, data.StateHint = http.StatusGone, "off", text.Disabled, text.DisabledHint
	} else if err != nil {
		data.State, data.StateText, data.StateHint = "off", text.Empty, text.EmptyHint
		switch EmptyReason(bundle.Status, now) {
		case StateExpired:
			data.StateText, data.StateHint = text.Expired, text.AskHint
		case StateQuota:
			data.StateText, data.StateHint = text.Quota, text.QuotaHint
		}
	}
	if !bundle.Disabled {
		data.addStatus(bundle.Status)
	}
	if data.State == "on" {
		for _, p := range activeProfiles(entries, now) {
			data.Names = append(data.Names, p.name)
		}
		if origin := h.publicOrigin(r); origin != "" {
			data.addLink(origin+r.URL.Path, bundle.Title, r.UserAgent())
			if len(xrayProfiles(entries, now)) == 0 {
				data.XrayLink = ""
			}
		}
	}
	var page bytes.Buffer
	if err := pageTemplate.Execute(&page, data); err != nil {
		return false
	}
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Language", text.Lang)
	header.Set("Content-Security-Policy", pagePolicy)
	header.Set("X-Robots-Tag", "noindex, nofollow")
	header.Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(page.Bytes())
	}
	return true
}

func (d *pageData) addStatus(status *Status) {
	if status == nil {
		return
	}
	if status.ExpiresAt == nil {
		d.Until = d.Text.NoEnd
	} else {
		// The stored moment is the first one without access, midnight UTC after the last day.
		d.Until = d.Text.date(status.ExpiresAt.UTC().Add(-time.Nanosecond))
	}
	if status.QuotaBytes == nil || status.UsedBytes == nil || *status.QuotaBytes <= 0 {
		return
	}
	quota, used := *status.QuotaBytes, max(*status.UsedBytes, 0)
	d.ShowUsage = true
	d.Left = fmt.Sprintf(d.Text.LeftOf, d.Text.bytes(max(quota-used, 0)), d.Text.bytes(quota))
	d.LeftShare = int(float64(max(quota-used, 0)) / float64(quota) * 100)
	d.LeftNote = d.Text.LeftNote
	if status.UsageAt != nil {
		d.LeftNote += " " + fmt.Sprintf(d.Text.Measured, d.Text.date(status.UsageAt.UTC()))
	}
}

func (d *pageData) addLink(link, title, agent string) {
	code, err := qrcode.New(link, qrcode.Medium)
	if err != nil {
		return
	}
	code.DisableBorder = true
	bitmap := code.Bitmap()
	var path strings.Builder
	for y, row := range bitmap {
		for x := 0; x < len(row); x++ {
			start := x
			for x < len(row) && row[x] {
				x++
			}
			if x > start {
				fmt.Fprintf(&path, "M%d %dh%dv1h-%dz", start, y, x-start, x-start)
			}
		}
	}
	// The view box adds the quiet zone of three modules on each side.
	d.Link, d.QRSize, d.QRPath = link, len(bitmap)+6, path.String()
	d.MihomoLink, d.XrayLink = link+"?format="+formatMihomo, link+"?format="+formatXray
	here, other := pageApps(link, d.MihomoLink, title, agent)
	d.Here, d.Other = pageList{d.Text, here}, pageList{d.Text, other}
}

const (
	android = "android"
	ios     = "ios"
	desktop = "desktop"
)

// pageApps lists the apps for the device of the reader, and then the others.
func pageApps(link, mihomoLink, title, agent string) (here, other []pageApp) {
	query := func(base, address string) string {
		return base + "?url=" + url.QueryEscape(address) + "&name=" + url.QueryEscape(title)
	}
	const tunnelInstall = "https://github.com/agentram/xraykeeper-android/releases/latest"
	device, second, tunnel := "", "", ""
	switch {
	case strings.Contains(agent, "Android"):
		device = android
		// Only this app gets the link: a scheme alone can be claimed by any app.
		tunnel = "intent://add?url=" + url.QueryEscape(link) + "#Intent;scheme=xraykeeper;" +
			"package=io.github.agentram.xraykeeper.tunnel;S.browser_fallback_url=" + url.QueryEscape(tunnelInstall) + ";end"
	case strings.Contains(agent, "iPhone") || strings.Contains(agent, "iPad"):
		device = ios
	case strings.Contains(agent, "Macintosh"):
		// Safari on an iPad names itself a Mac.
		device, second = desktop, ios
	case strings.Contains(agent, "Windows") || strings.Contains(agent, "Linux"):
		device = desktop
	}
	for _, app := range []struct {
		name, open, install string
		devices             []string
	}{
		{"XrayKeeper Tunnel", tunnel, tunnelInstall, []string{android}},
		{"v2rayNG", query("v2rayng://install-config", link), "https://github.com/2dust/v2rayNG/releases", []string{android}},
		{"Streisand", "streisand://import/" + link, "https://apps.apple.com/us/app/streisand/id6450534064", []string{ios}},
		{"Hiddify", query("hiddify://install-config", link), "https://github.com/hiddify/hiddify-app/releases", []string{android, ios, desktop}},
		{"Happ", "happ://add/" + link, "https://www.happ.su/main/", []string{android, ios, desktop}},
		{"v2rayN", "", "https://github.com/2dust/v2rayN/releases", []string{desktop}},
		{"Clash Verge", query("clash://install-config", mihomoLink), "https://github.com/clash-verge-rev/clash-verge-rev/releases", []string{desktop}},
		{"Clash Meta", query("clash://install-config", mihomoLink), "https://github.com/MetaCubeX/ClashMetaForAndroid/releases", []string{android}},
	} {
		// #nosec G203 -- fixed schemes; the address holds a checked host, ID and token
		item := pageApp{Name: app.name, Open: template.URL(app.open), Install: app.install}
		if device == "" || slices.Contains(app.devices, device) || slices.Contains(app.devices, second) {
			here = append(here, item)
		} else {
			other = append(other, item)
		}
	}
	return here, other
}
