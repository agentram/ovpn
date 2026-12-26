package subscription

import (
	"crypto/tls"
	"encoding/base64"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

const browserAgent = "Mozilla/5.0 (Linux; Android 16) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Mobile Safari/537.36"

func browserHeaders() map[string]string {
	return map[string]string{
		"User-Agent": browserAgent, "Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "none",
	}
}

func requestAs(h http.Handler, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://sub.example.test"+path, nil)
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func managedFixture(t *testing.T, store *Store, entries []Entry, status *Status) (string, string) {
	t.Helper()
	id, token, err := store.PublishManaged("", "fixture", tokenHash("managed-identity"), entries, status, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return id, "/sub/" + id + "/" + token
}

func TestAppsKeepTheirAnswer(t *testing.T) {
	_, store, handler := openFixture(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	handler.now = func() time.Time { return now }
	expiry := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	id, path := managedFixture(t, store, []Entry{{Link: fixtureLink}},
		&Status{State: StateActive, ExpiresAt: &expiry, QuotaBytes: int64p(100), UsedBytes: int64p(40)})
	// The whole answer of version 2.1.0.
	list := base64.StdEncoding.EncodeToString([]byte(fixtureLink + "\n"))
	headers := http.Header{
		"Cache-Control": {"no-store, private"}, "Pragma": {"no-cache"}, "Referrer-Policy": {"no-referrer"},
		"X-Content-Type-Options": {"nosniff"}, "Ovpn-Delivery-Version": {"1"}, "Ovpn-Subscription-Id": {id},
		"Ovpn-Subscription-Revision": {ProfileRevision(list)},
		"Subscription-Userinfo":      {"upload=0; download=40; total=100; expire=1801440000"},
		"Content-Type":               {"text/plain; charset=utf-8"},
		"Profile-Title":              {"base64:" + base64.StdEncoding.EncodeToString([]byte("xraykeeper"))},
		"Profile-Update-Interval":    {"6"},
	}
	without := func(name string) map[string]string {
		h := browserHeaders()
		delete(h, name)
		return h
	}
	with := func(name, value string) map[string]string {
		h := browserHeaders()
		h[name] = value
		return h
	}
	for name, tc := range map[string]struct {
		query   string
		headers map[string]string
	}{
		"no headers": {},
		"v2rayNG":    {headers: map[string]string{"User-Agent": "v2rayNG/2.0.0"}},
		// The default Accept header of HttpURLConnection on Android.
		"Java":                  {headers: map[string]string{"User-Agent": "Dalvik/2.1.0", "Accept": "text/html, image/gif, image/jpeg, *; q=.2, */*; q=.2"}},
		"app as a browser":      {headers: map[string]string{"User-Agent": browserAgent, "Accept": "text/html"}},
		"fetch in a web view":   {headers: with("Sec-Fetch-Mode", "cors")},
		"frame":                 {headers: with("Sec-Fetch-Dest", "iframe")},
		"no destination":        {headers: without("Sec-Fetch-Dest")},
		"own name":              {headers: with("User-Agent", "Happ/4.0")},
		"any type":              {headers: with("Accept", "*/*")},
		"Mihomo core":           {headers: map[string]string{"User-Agent": "clash.meta/v1.19.35"}},
		"unknown format":        {query: "?format=other"},
		"list asked by browser": {query: "?format=base64", headers: browserHeaders()},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			got := requestAs(handler, method, path+tc.query, tc.headers)
			body := list
			if method == http.MethodHead {
				body = ""
			}
			if got.Code != 200 || got.Body.String() != body || !maps.EqualFunc(got.Header(), headers, func(a, b []string) bool {
				return len(a) == 1 && a[0] == b[0]
			}) {
				t.Errorf("%s, %s: the answer changed: %d %v %q", name, method, got.Code, got.Header(), got.Body)
			}
		}
	}
}

func TestBrowserGetsNothingForUnknownLink(t *testing.T) {
	_, store, handler := openFixture(t)
	id, path := managedFixture(t, store, []Entry{{Link: fixtureLink}}, nil)
	unmanaged, token, err := store.Publish("", "alice", "", []Entry{{Link: fixtureLink}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Publish(unmanaged, "alice", "", nil, false); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"/sub/" + id + "/" + newToken(), "/sub/" + strings.Repeat("0", 32) + "/" + newToken(), "/sub/" + id,
		path + "/", "/sub/probe/invalid", "/device/" + tokenHash("x") + "/" + newToken(), "/other",
		"/sub/" + unmanaged + "/" + token,
	} {
		for _, query := range []string{"", "?format=page", "?format=mihomo", "?format=xray"} {
			app, browser := requestAs(handler, http.MethodGet, target, nil), requestAs(handler, http.MethodGet, target+query, browserHeaders())
			if browser.Code != http.StatusNotFound || browser.Body.Len() != 0 ||
				!maps.EqualFunc(app.Header(), browser.Header(), func(a, b []string) bool { return a[0] == b[0] }) {
				t.Errorf("%s%s: %d %v", target, query, browser.Code, browser.Header())
			}
		}
	}
}

func TestSubscriptionPage(t *testing.T) {
	_, store, handler := openFixture(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	handler.now = func() time.Time { return now }
	expiry := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	const gb = 1 << 30
	id, path := managedFixture(t, store, []Entry{{Link: strings.Split(fixtureLink, "#")[0] + "#" + url.PathEscape(`<b>"Berlin"</b>`)}},
		&Status{State: StateActive, ExpiresAt: &expiry, QuotaBytes: int64p(300 * gb), UsedBytes: int64p(100 * gb), UsageAt: &now})
	if _, err := store.SetInfo(id, Info{SupportURL: "https://t.me/example?a=1&b=2", Announce: `<script>alert("x")</script>`}); err != nil {
		t.Fatal(err)
	}
	page := requestAs(handler, http.MethodGet, path, browserHeaders())
	body := page.Body.String()
	for _, want := range []string{
		`<html lang="en">`, "Access is on", "31 January 2027", "200\u00a0GB of 300\u00a0GB", "Measured on 25 December 2026.",
		"https://sub.example.test" + path + "</p>", `href="https://t.me/example?a=1&amp;b=2"`,
		"&lt;script&gt;alert(", "&lt;b&gt;&#34;Berlin&#34;&lt;/b&gt;", `class="qr"`,
		"v2rayng://install-config?url=" + url.QueryEscape("https://sub.example.test"+path) + "&amp;name=xraykeeper",
		"clash://install-config?url=" + url.QueryEscape("https://sub.example.test"+path+"?format=mihomo"),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, never := range []string{"<script", "ZgotmplZ", "vless://", "11111111-", "<link rel=\"stylesheet", "src="} {
		if strings.Contains(body, never) {
			t.Errorf("page contains %q", never)
		}
	}
	for name, want := range map[string]string{
		"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store, private", "Referrer-Policy": "no-referrer",
		"X-Robots-Tag": "noindex, nofollow", "Content-Security-Policy": pagePolicy, "X-Content-Type-Options": "nosniff",
	} {
		if got := page.Header().Get(name); page.Code != 200 || got != want {
			t.Errorf("%s = %q", name, got)
		}
	}
	if !strings.HasPrefix(pagePolicy, "default-src 'none'; style-src 'sha256-") || strings.Contains(pagePolicy, "unsafe") ||
		!strings.Contains(body, "<style>"+pageCSS+"</style>") {
		t.Error("the policy does not match the style sheet")
	}
	if head := requestAs(handler, http.MethodHead, path, browserHeaders()); head.Body.Len() != 0 || head.Header().Get("Content-Security-Policy") == "" {
		t.Error("HEAD does not describe the page")
	}
	// An older browser sends no Sec-Fetch headers; the parameter opens the page there.
	if got := requestAs(handler, http.MethodGet, path+"?format=page", nil); !strings.Contains(got.Body.String(), "Access is on") {
		t.Error("the parameter does not open the page")
	}
	if local := request(handler, http.MethodGet, path+"?format=page"); !strings.Contains(local.Body.String(), "example.com") {
		t.Error("the page does not use the public name")
	}
	hidden := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8088"+path+"?format=page", nil)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, hidden)
	if text := answer.Body.String(); strings.Contains(text, "127.0.0.1") || !strings.Contains(text, "Copy the address of this page") {
		t.Error("the page shows the address of the service behind a proxy")
	}
}

func TestSubscriptionPageStates(t *testing.T) {
	_, store, handler := openFixture(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	handler.now = func() time.Time { return now }
	past := now.Add(-time.Hour)
	id, path := managedFixture(t, store, []Entry{{Link: fixtureLink}}, &Status{State: StateActive})
	key := tokenHash("managed-identity")
	for _, tc := range []struct {
		language, want string
		status         *Status
		disabled       bool
		code           int
	}{
		{"ru-RU,ru;q=0.9,en;q=0.8", "Срок доступа закончился", &Status{State: StateExpired, ExpiresAt: &past}, false, 200},
		{"de, zh-CN;q=0.8, en;q=0.5", "流量已用完", &Status{State: StateQuota, QuotaBytes: int64p(100), UsedBytes: int64p(120)}, false, 200},
		{"", "No connection is available now", nil, false, 200},
		{"de", "Access is turned off", nil, true, 410},
	} {
		if _, _, err := store.PublishManaged(id, "fixture", key, nil, tc.status, false, tc.disabled); err != nil {
			t.Fatal(err)
		}
		headers := browserHeaders()
		headers["Accept-Language"] = tc.language
		got := requestAs(handler, http.MethodGet, path, headers)
		if got.Code != tc.code || !strings.Contains(got.Body.String(), "<h1>"+tc.want+"</h1>") || strings.Contains(got.Body.String(), "sub.example.test") {
			t.Errorf("%q: %d\n%s", tc.want, got.Code, got.Body)
		}
	}
}

func TestPageTextsAreComplete(t *testing.T) {
	for language, text := range pageTexts {
		if text.Lang == "" || !strings.HasPrefix(text.Lang, language) || text.units[3] == "" || language != "zh" && len(text.months) != 12 {
			t.Errorf("%s is incomplete", language)
		}
		for i, value := range []string{text.On, text.OnHint, text.Expired, text.AskHint, text.Quota, text.QuotaHint, text.Disabled,
			text.DisabledHint, text.Empty, text.EmptyHint, text.Until, text.NoEnd, text.Left, text.LeftOf, text.LeftNote, text.Measured,
			text.Support, text.Website, text.Connect, text.ScanHint, text.CopyFromBrowser, text.Add, text.Get, text.PasteHint,
			text.LinkTitle, text.LinkHint, text.Others, text.OtherLinks, text.Connections, text.Private} {
			if value == "" {
				t.Errorf("%s: text %d is empty", language, i)
			}
		}
	}
	ru := pageTexts["ru"]
	for n, want := range map[int64]string{0: "0\u00a0МБ", 5 << 20: "5\u00a0МБ", 3 << 29: "1,5\u00a0ГБ", 1 << 40: "1\u00a0ТБ", 1<<40 - 1: "1\u00a0ТБ"} {
		if got := ru.bytes(n); got != want {
			t.Errorf("bytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestPageHidesFormatsWithoutProfiles(t *testing.T) {
	_, store, handler := openFixture(t)
	_, plain := managedFixture(t, store, []Entry{{Link: bareLink}}, nil)
	_, both := managedFixture(t, store, []Entry{{Link: bareLink}, {Link: visionLink}}, nil)
	for path, want := range map[string]bool{plain: false, both: true} {
		body := requestAs(handler, http.MethodGet, path, browserHeaders()).Body.String()
		if strings.Contains(body, "?format=xray") != want || !strings.Contains(body, "?format=mihomo") {
			t.Errorf("the Xray link is shown: %v", !want)
		}
	}
}

func TestPageAppsForDevice(t *testing.T) {
	for agent, want := range map[string][]string{
		browserAgent: {"XrayKeeper Tunnel", "v2rayNG", "Hiddify", "Happ", "Clash Meta"},
		"Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X)": {"Streisand", "Hiddify", "Happ"},
		// An iPad sends the same name.
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)": {"Streisand", "Hiddify", "Happ", "v2rayN", "Clash Verge"},
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64)":       {"Hiddify", "Happ", "v2rayN", "Clash Verge"},
	} {
		here, other := pageApps("https://sub.example.test/sub/1/2", "https://sub.example.test/sub/1/2", "x", agent)
		var names []string
		for _, app := range here {
			names = append(names, app.Name)
		}
		for _, app := range append(here, other...) {
			want := ""
			if agent == browserAgent {
				want = "intent://add?url=https%3A%2F%2Fsub.example.test%2Fsub%2F1%2F2#Intent;scheme=xraykeeper;" +
					"package=io.github.agentram.xraykeeper.tunnel;S.browser_fallback_url=" +
					"https%3A%2F%2Fgithub.com%2Fagentram%2Fxraykeeper-android%2Freleases%2Flatest;end"
			}
			if app.Name == "XrayKeeper Tunnel" && string(app.Open) != want {
				t.Errorf("%s: opens the app with %q", agent, app.Open)
			}
		}
		if !slices.Equal(names, want) || len(here)+len(other) != 8 {
			t.Errorf("%s: %q", agent, names)
		}
	}
}

func TestPageAddress(t *testing.T) {
	_, store, handler := openFixture(t)
	_, path := managedFixture(t, store, []Entry{{Link: fixtureLink}}, nil)
	for _, tc := range []struct{ setting, host, serverName, want string }{
		// The setting wins over every name in the request.
		{"https://vpn.example.test", "evil.example", "", "https://vpn.example.test"},
		{"https://vpn.example.test", "127.0.0.1:8088", "", "https://vpn.example.test"},
		// A proxy of the operator passed the name on.
		{"", "Sub.example.test:8443", "", "https://sub.example.test:8443"},
		{"", "192.0.2.10", "", "https://192.0.2.10"},
		{"", "[2001:db8::1]:8443", "", "https://[2001:db8::1]:8443"},
		// The service has its own certificate.
		{"", "sub.example.test:8443", "sub.example.test", "https://sub.example.test:8443"},
		{"", "evil.example", "sub.example.test", ""},
		// Nothing useful is known.
		{"", "LocalHost:8088", "", ""},
		{"", "127.0.0.1:8088", "", ""},
		{"", "[::1]:8088", "", ""},
		{"", "[::ffff:127.0.0.1]:8088", "", ""},
		{"", "0.0.0.0:8088", "", ""},
		{"", "", "", ""},
		{"", "sub.example.test:0", "", ""},
		{"", "sub.example.test:65536", "", ""},
		{"", "sub.example.test:", "", ""},
		{"", "sub..example.test", "", ""},
		{"", "-sub.example.test", "", ""},
		{"", "1.2.3", "", ""},
		{"", "0x7f.1", "", ""},
		{"", "[sub]", "", ""},
		{"", "2001:db8::1", "", ""},
		{"", "a@sub.example.test", "", ""},
		{"", strings.Repeat("a", 64) + ".test", "", ""},
	} {
		handler.origin = tc.setting
		r := httptest.NewRequest(http.MethodGet, path+"?format=page", nil)
		r.Host = tc.host
		if tc.serverName != "" {
			r.TLS = &tls.ConnectionState{ServerName: tc.serverName}
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		body := w.Body.String()
		if tc.want == "" {
			if strings.Contains(body, path) || !strings.Contains(body, "Copy the address of this page") {
				t.Errorf("%q with TLS name %q: the page shows a link", tc.host, tc.serverName)
			}
		} else if !strings.Contains(body, ">"+tc.want+path+"</p>") || !strings.Contains(body, url.QueryEscape(tc.want+path)) {
			t.Errorf("%q with setting %q: the page does not show %s", tc.host, tc.setting, tc.want)
		}
	}
}

func TestParsePublicOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Sub.example.test": "https://sub.example.test", "https://sub.example.test:8443/": "https://sub.example.test:8443",
		"http://sub.example.test": "", "sub.example.test": "", "https://": "", "https://sub.example.test/path": "",
		"https://user@sub.example.test": "", "https://sub.example.test?x": "", "https://sub.example.test#x": "", "https://пример.test": "",
	} {
		if got, err := ParsePublicOrigin(raw); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q, %v", raw, got, err)
		}
	}
	if (ServeOptions{Dir: "bundles", Listen: "127.0.0.1:8088", PublicURL: "sub.example.test"}).Validate() == nil {
		t.Error("a wrong --public-url is accepted")
	}
}
