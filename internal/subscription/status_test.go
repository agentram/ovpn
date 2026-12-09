package subscription

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func int64p(v int64) *int64 { return &v }

func TestUserinfoHeaderFormat(t *testing.T) {
	expiry := time.Unix(1767225600, 0).UTC()
	for _, tc := range []struct {
		name   string
		status *Status
		want   string
	}{
		{"no status", nil, ""},
		{"nothing known", &Status{State: StateActive}, ""},
		{"quota and expiry", &Status{QuotaBytes: int64p(100), UsedBytes: int64p(62), ExpiresAt: &expiry},
			"upload=0; download=62; total=100; expire=1767225600"},
		{"expiry only", &Status{ExpiresAt: &expiry}, "expire=1767225600"},
		{"quota only", &Status{QuotaBytes: int64p(100), UsedBytes: int64p(0)}, "upload=0; download=0; total=100"},
		{"usage without quota", &Status{UsedBytes: int64p(5)}, ""},
		{"invalid values", &Status{QuotaBytes: int64p(0), UsedBytes: int64p(-1)}, ""},
	} {
		if got := Userinfo(tc.status); got != tc.want {
			t.Errorf("%s: Userinfo = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestManagedSubscriptionReportsAccessStatus(t *testing.T) {
	_, store, handler := openFixture(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	handler.now = func() time.Time { return now }
	key := tokenHash("managed-identity")
	future, past := now.Add(24*time.Hour), now.Add(-time.Hour)
	active := &Status{State: StateActive, ExpiresAt: &future, QuotaBytes: int64p(100), UsedBytes: int64p(85), UsageAt: &now}
	id, token, err := store.PublishManaged("", "fixture", key, []Entry{{Link: fixtureLink}}, active, false, false)
	if err != nil {
		t.Fatal(err)
	}
	path := "/sub/" + id + "/" + token
	want := "upload=0; download=85; total=100; expire=" + strconv.FormatInt(future.Unix(), 10)
	if got := request(handler, http.MethodGet, path); got.Code != 200 || got.Header().Get("Subscription-Userinfo") != want ||
		got.Header().Get("OVPN-Subscription-State") != "" {
		t.Fatalf("active answer = %d %q", got.Code, got.Header().Get("Subscription-Userinfo"))
	}
	if got := request(handler, http.MethodHead, path); got.Header().Get("Subscription-Userinfo") != want {
		t.Fatal("HEAD answer lacks access status")
	}

	for _, tc := range []struct {
		name   string
		status *Status
		state  string
		header bool
	}{
		{"quota", &Status{State: StateQuota, QuotaBytes: int64p(100), UsedBytes: int64p(101)}, "quota", true},
		{"expired", &Status{State: StateExpired, ExpiresAt: &past}, "expired", true},
		{"expired since publication", &Status{State: StateActive, ExpiresAt: &past}, "expired", true},
		{"unknown future state", &Status{State: "paused"}, "empty", false},
		{"no reason", &Status{}, "empty", false},
		{"published without status", nil, "empty", false},
	} {
		if _, _, err := store.PublishManaged(id, "fixture", key, nil, tc.status, false, false); err != nil {
			t.Fatal(err)
		}
		got := request(handler, http.MethodGet, path)
		if got.Code != 204 || got.Header().Get("OVPN-Subscription-State") != tc.state ||
			(got.Header().Get("Subscription-Userinfo") != "") != tc.header {
			t.Fatalf("%s: answer = %d %q %q", tc.name, got.Code, got.Header().Get("OVPN-Subscription-State"),
				got.Header().Get("Subscription-Userinfo"))
		}
	}

	// A per-entry expiry hides the last profile at request time; the status explains it.
	if _, _, err := store.PublishManaged(id, "fixture", key, []Entry{{Link: fixtureLink, ExpiresAt: &future}},
		&Status{State: StateActive, ExpiresAt: &future}, false, false); err != nil {
		t.Fatal(err)
	}
	now = future
	if got := request(handler, http.MethodGet, path); got.Code != 204 || got.Header().Get("OVPN-Subscription-State") != "expired" {
		t.Fatalf("expiry at request time = %d %q", got.Code, got.Header().Get("OVPN-Subscription-State"))
	}

	if _, _, err := store.PublishManaged(id, "fixture", key, nil, nil, false, true); err != nil {
		t.Fatal(err)
	}
	if got := request(handler, http.MethodGet, path); got.Code != 410 || got.Header().Get("OVPN-Subscription-State") != "disabled" {
		t.Fatal("disabled subscription changed its answer")
	}
}

// Bundles written before the status block existed, and bundles with fields added by a
// later version, keep today's answers.
func TestManagedBundleJSONCompatibility(t *testing.T) {
	dir, store, handler := openFixture(t)
	key := tokenHash("managed-identity")
	id, token, err := store.PublishManaged("", "fixture", key, []Entry{{Link: fixtureLink}}, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"status"`) {
		t.Fatal("bundle without status writes a status block")
	}
	path := "/sub/" + id + "/" + token
	if got := request(handler, http.MethodGet, path); got.Code != 200 || got.Header().Get("Subscription-Userinfo") != "" {
		t.Fatal("old bundle changed its answer")
	}
	newer := strings.Replace(string(raw), `"managed_key"`, `"status": {"state": "paused", "region_hint": "x"},
  "future_field": true,
  "managed_key"`, 1)
	newer = strings.Replace(newer, `"link"`, `"note": "x", "link"`, 1)
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	got := request(handler, http.MethodGet, path)
	if got.Code != 200 || got.Header().Get("Subscription-Userinfo") != "" {
		t.Fatalf("bundle with unknown fields answered %d", got.Code)
	}
}

// Activated devices read the same managed bundle and receive the same status.
func TestActivatedDeviceReceivesAccessStatus(t *testing.T) {
	_, store, handler := openFixture(t)
	invites, err := OpenInvites(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler.invites = invites
	now := time.Now().UTC()
	handler.now = func() time.Time { return now }
	key := tokenHash("managed-identity")
	status := &Status{State: StateActive, QuotaBytes: int64p(100), UsedBytes: int64p(40)}
	id, _, err := store.PublishManaged("", "fixture", key, []Entry{{Link: fixtureLink}}, status, false, false)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := store.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	code := issueFixture(t, invites, bundle, now)
	session := newToken()
	if postActivation(handler, code, session) != http.StatusNoContent {
		t.Fatal("activation failed")
	}
	path := "/device/" + tokenHash(code) + "/" + session
	if got := request(handler, http.MethodGet, path); got.Code != 200 ||
		got.Header().Get("Subscription-Userinfo") != "upload=0; download=40; total=100" {
		t.Fatalf("device answer = %d %q", got.Code, got.Header().Get("Subscription-Userinfo"))
	}
	status.State, status.UsedBytes = StateQuota, int64p(100)
	if _, _, err := store.PublishManaged(id, "fixture", key, nil, status, false, false); err != nil {
		t.Fatal(err)
	}
	if got := request(handler, http.MethodGet, path); got.Code != 204 || got.Header().Get("OVPN-Subscription-State") != "quota" {
		t.Fatalf("device empty answer = %d %q", got.Code, got.Header().Get("OVPN-Subscription-State"))
	}
}
