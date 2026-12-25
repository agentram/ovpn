package subscription

import (
	"net/url"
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
