package subscription

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxAnnounceLength is in characters: Happ shows at most 200.
	MaxAnnounceLength = 200
	maxInfoURLLength  = 512
)

// Info is what the operator tells everybody who uses a subscription. Apps show it next to the
// profiles, and the subscription page shows it too.
type Info struct {
	SupportURL string `json:"support_url,omitempty"`
	PageURL    string `json:"profile_page_url,omitempty"`
	Announce   string `json:"announce,omitempty"`
}

// ValidateInfoURL accepts what every app with these headers opens: an HTTPS address in ASCII.
func ValidateInfoURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil:
		return errors.New("use a full address that starts with https://, such as https://t.me/example")
	case len(raw) > maxInfoURLLength:
		return errors.New("the address is longer than 512 characters")
	case strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r >= 0x7f }) >= 0:
		return errors.New("the address may contain only Latin letters, digits and signs; copy it from the address bar of a browser")
	}
	return nil
}

// ValidateAnnounce accepts one line of text in any language.
func ValidateAnnounce(text string) error {
	switch {
	case !utf8.ValidString(text) || strings.TrimSpace(text) == "" || strings.IndexFunc(text, unicode.IsControl) >= 0:
		return errors.New("the announcement must be one line of text")
	case utf8.RuneCountInString(text) > MaxAnnounceLength:
		return errors.New("the announcement is longer than 200 characters; apps do not show the rest")
	}
	return nil
}

func (i Info) Validate() error {
	for _, address := range []string{i.SupportURL, i.PageURL} {
		if address != "" {
			if err := ValidateInfoURL(address); err != nil {
				return err
			}
		}
	}
	if i.Announce != "" {
		return ValidateAnnounce(i.Announce)
	}
	return nil
}

// info returns what may be shown. A bundle with a damaged value still delivers its profiles.
func (b Bundle) info() Info {
	if b.Info == nil || b.Info.Validate() != nil {
		return Info{}
	}
	return *b.Info
}

func (i Info) setHeaders(header http.Header) {
	if i.SupportURL != "" {
		header.Set("Support-Url", i.SupportURL)
	}
	if i.PageURL != "" {
		header.Set("Profile-Web-Page-Url", i.PageURL)
	}
	if i.Announce != "" {
		header.Set("Announce", "base64:"+base64.StdEncoding.EncodeToString([]byte(i.Announce)))
	}
}

// SetInfo saves what a subscription tells its users and reports whether that changed it.
func (s *Store) SetInfo(id string, info Info) (bool, error) {
	if err := info.Validate(); err != nil {
		return false, err
	}
	unlock, err := s.lock(id)
	if err != nil {
		return false, err
	}
	defer unlock()
	bundle, err := s.Read(id)
	if err != nil {
		return false, err
	}
	current := Info{}
	if bundle.Info != nil {
		current = *bundle.Info
	}
	if current == info {
		return false, nil
	}
	bundle.Info = nil
	if info != (Info{}) {
		bundle.Info = &info
	}
	return true, s.write(bundle)
}
