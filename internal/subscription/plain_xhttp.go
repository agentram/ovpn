package subscription

import (
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// plainXHTTP reports whether a link is XHTTP with neither TLS nor VLESS Encryption.
func plainXHTTP(link string) bool {
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	none := func(name string) bool {
		value := u.Query().Get(name)
		return value == "" || strings.EqualFold(value, "none")
	}
	return strings.EqualFold(u.Query().Get("type"), "xhttp") && none("security") && none("encryption")
}

// LinkEntries lists what the HTTPS link of the subscription delivers. A server that offers
// nothing but plain XHTTP keeps it.
func (b Bundle) LinkEntries() []Entry {
	if !b.OmitPlainXHTTP {
		return b.Entries
	}
	other := map[int64]bool{}
	for _, entry := range b.Entries {
		if !plainXHTTP(entry.Link) {
			other[entry.NodeID] = true
		}
	}
	var entries []Entry
	for _, entry := range b.Entries {
		if !other[entry.NodeID] || !plainXHTTP(entry.Link) {
			entries = append(entries, entry)
		}
	}
	return entries
}

// vlessOnly is what XrayKeeper Tunnel gets. Its present versions refuse the whole list when one
// link has a scheme that they do not know.
func vlessOnly(entries []Entry) []Entry {
	return slices.DeleteFunc(slices.Clone(entries), func(entry Entry) bool { return !strings.HasPrefix(entry.Link, "vless://") })
}

// listFor returns the entries of the plain list. XrayKeeper Tunnel comes with a code, or with a
// link and "Accept: text/plain". Versions before 0.7.0 refuse a whole list with a link type that they
// do not know, so a newer one says what it can read: "Accept: text/plain; links=hysteria2".
func (b Bundle) listFor(r *http.Request) []Entry {
	entries, accept := b.LinkEntries(), r.Header.Get("Accept")
	if strings.HasPrefix(r.URL.Path, "/device/") {
		entries = b.Entries
	} else if accept != "text/plain" {
		return entries
	}
	if _, params, err := mime.ParseMediaType(accept); err == nil && params["links"] == "hysteria2" {
		return entries
	}
	return vlessOnly(entries)
}

// OmitsPlainXHTTP reports whether the link delivers less than XrayKeeper Tunnel gets.
func (b Bundle) OmitsPlainXHTTP() bool { return len(b.LinkEntries()) < len(b.Entries) }

// OfferPlainXHTTP saves whether the HTTPS link of a subscription lists plain XHTTP.
func (s *Store) OfferPlainXHTTP(id string, offer bool) error {
	unlock, err := s.lock(id)
	if err != nil {
		return err
	}
	defer unlock()
	bundle, err := s.Read(id)
	if err != nil {
		return err
	}
	bundle.OmitPlainXHTTP = !offer
	return s.write(bundle)
}
