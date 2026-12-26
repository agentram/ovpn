package model

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ProfileChange is what an operator can do with a profile of a server.
type ProfileChange string

const (
	ProfileEnable      ProfileChange = "enable"
	ProfileDisable     ProfileChange = "disable"
	ProfileMakeDefault ProfileChange = "default"
)

// Codes of ProfileReason, with their parameters.
const (
	ReasonXrayTooOld       = "XRAY_TOO_OLD"           // needs, has
	ReasonPortConflict     = "PORT_CONFLICT"          // port, profile
	ReasonRoleUnsupported  = "ROLE_UNSUPPORTED"       // role
	ReasonProfileRequired  = "PROFILE_REQUIRED"       // profile: the change needs it on the server
	ReasonProfileInUse     = "PROFILE_IN_USE"         // profile: it works only with the one to turn off
	ReasonEntryNeeds       = "ENTRY_NEEDS_PROFILE"    // profile, entry, state: attached or routed
	ReasonDomainRequired   = "DOMAIN_REQUIRED"        // no parameters
	ReasonDefaultProfile   = "DEFAULT_PROFILE"        // no parameters
	ReasonLastProfile      = "LAST_PROFILE"           // no parameters
	ReasonCertificate      = "CERTIFICATE_NEEDED"     // does not block
	ReasonDeliveryRequires = "DELIVERY_NEEDS_PROFILE" // profile; does not block
)

// ProfileReason says why a change of a profile is not possible, or what else it needs.
type ProfileReason struct {
	Code   string            `json:"code"`
	Params map[string]string `json:"params,omitempty"`
	// Blocks is false for a change that is possible, but needs something before the next deploy.
	Blocks bool   `json:"blocks"`
	Text   string `json:"text"`
	// Next is the next step for the command line.
	Next string `json:"next,omitempty"`
}

func (r ProfileReason) err() error {
	return errors.New(r.Text + "; " + r.Next)
}

// ProfileFacts is what the rules need and the server record does not have.
type ProfileFacts struct {
	HasDomain bool
	Delivery  bool   // the server delivers subscriptions
	Entry     string // an entry server that sends its traffic here
	Attached  bool   // it is attached; otherwise its last deploy still uses this server
}

// ProfileOption is a profile with the reasons for each change on one server. A list is empty when
// nothing stands in the way.
type ProfileOption struct {
	Name string `json:"name"`
	// NeedsRelease is the first release that can open a workspace with this profile, if not all can.
	NeedsRelease string          `json:"needsRelease,omitempty"`
	Enable       []ProfileReason `json:"enable"`
	Disable      []ProfileReason `json:"disable"`
	MakeDefault  []ProfileReason `json:"makeDefault"`
}

// ProfileOptions applies the rules to every profile.
func (s Server) ProfileOptions(facts ProfileFacts) []ProfileOption {
	options := make([]ProfileOption, 0, len(transportProfiles))
	for _, p := range transportProfiles {
		options = append(options, ProfileOption{Name: p.Name, NeedsRelease: p.NeedsRelease,
			Enable:      s.ProfileReasons(ProfileEnable, p.Name, facts),
			Disable:     s.ProfileReasons(ProfileDisable, p.Name, facts),
			MakeDefault: s.ProfileReasons(ProfileMakeDefault, p.Name, facts)})
	}
	return options
}

// CheckProfileChange returns the first reason that blocks the change.
func (s Server) CheckProfileChange(change ProfileChange, profile string, facts ProfileFacts) error {
	for _, reason := range s.ProfileReasons(change, profile, facts) {
		if reason.Blocks {
			return reason.err()
		}
	}
	return nil
}

// ProfileReasons is the one set of rules for the profiles of a server. It is empty for a change that
// changes nothing.
func (s Server) ProfileReasons(change ProfileChange, profile string, facts ProfileFacts) []ProfileReason {
	reasons := []ProfileReason{}
	add := func(code string, blocks bool, text, next string, params ...string) {
		r := ProfileReason{Code: code, Blocks: blocks, Text: text, Next: next}
		for i := 0; i+1 < len(params); i += 2 {
			if r.Params == nil {
				r.Params = map[string]string{}
			}
			r.Params[params[i]] = params[i+1]
		}
		reasons = append(reasons, r)
	}
	profile = NormalizeTransportProfile(profile)
	enabled, isDefault := s.IsTransportProfileEnabled(profile), profile == s.NormalizedPrimaryProfile()
	switch change {
	case ProfileEnable:
		if enabled {
			return reasons
		}
	case ProfileDisable:
		if !enabled {
			return reasons
		}
	default:
		if isDefault {
			return reasons
		}
	}
	after := s.WithProfileChange(change, profile)

	if change == ProfileDisable {
		if isDefault {
			add(ReasonDefaultProfile, true, fmt.Sprintf("cannot disable primary profile %s on %s", profile, s.Name),
				fmt.Sprintf("switch primary first with `xraykeeper server profile switch %s <other-profile>`, then redeploy", s.Name))
		}
		if len(s.NormalizedEnabledProfiles()) == 1 {
			add(ReasonLastProfile, true, fmt.Sprintf("%s is the only profile of %s", profile, s.Name),
				fmt.Sprintf("turn on another one first with `xraykeeper server profile enable %s <other-profile>`", s.Name))
		}
		if profile == TransportProfileTLSSelfSNIWeb && s.IsTransportProfileEnabled(TransportProfileXHTTPTLS) {
			add(ReasonProfileInUse, true, fmt.Sprintf("profile %s works only next to %s", TransportProfileXHTTPTLS, profile),
				fmt.Sprintf("run `xraykeeper server profile disable %s %s` first", s.Name, TransportProfileXHTTPTLS), "profile", TransportProfileXHTTPTLS)
		}
	} else {
		if vpnOnly(profile) && s.IsProxy() {
			add(ReasonRoleUnsupported, true, profile+" is only supported on vpn servers", "choose another profile for an entry server", "role", ServerRoleProxy)
		}
		if profile == TransportProfileHysteria2 {
			if reason := hysteria2XrayReason(s.XrayVersion, s.Name); reason != nil {
				reasons = append(reasons, *reason)
			}
		}
		if change == ProfileEnable {
			for _, other := range s.NormalizedEnabledProfiles() {
				if conflictOn443(other, profile) {
					add(ReasonPortConflict, true, fmt.Sprintf("profile %s conflicts with an enabled 443/tcp profile on %s: %s", profile, s.Name, other),
						fmt.Sprintf("use `xraykeeper server profile switch %s %s` to make it primary and replace the conflicting profile, then redeploy", s.Name, profile),
						"port", "443/tcp", "profile", other)
				}
			}
		}
		if profile == TransportProfileXHTTPTLS && !s.IsTransportProfileEnabled(TransportProfileTLSSelfSNIWeb) {
			add(ReasonProfileRequired, true, fmt.Sprintf("profile %s works only next to the TLS profile", profile),
				fmt.Sprintf("run `xraykeeper server profile switch %s %s` first", s.Name, TransportProfileTLSSelfSNIWeb), "profile", TransportProfileTLSSelfSNIWeb)
		}
		if !enabled && needsCertificate(profile) {
			if !facts.HasDomain {
				add(ReasonDomainRequired, true, fmt.Sprintf("profile %s needs a domain name that leads to %s", profile, s.Name),
					fmt.Sprintf("run `xraykeeper server set-domain %s <domain>` first", s.Name))
			}
			if !s.UsesCertificate() {
				add(ReasonCertificate, false, "this profile needs a certificate on the server",
					fmt.Sprintf("`xraykeeper server certificate %s` gets one if it is missing", s.Name))
			}
		}
	}
	if s.IsVPN() && facts.Entry != "" && !after.IsTransportProfileEnabled(TransportProfileRealityTCPVision) {
		if params := []string{"profile", TransportProfileRealityTCPVision, "entry", facts.Entry, "state"}; facts.Attached {
			add(ReasonEntryNeeds, true, fmt.Sprintf("vpn backend %s is attached to a proxy and requires %s on 443/tcp", s.Name, TransportProfileRealityTCPVision),
				"detach it before disabling or replacing that profile", append(params, "attached")...)
		} else {
			add(ReasonEntryNeeds, true, fmt.Sprintf("HA entry %s still routes to vpn backend %s, which requires %s on 443/tcp", facts.Entry, s.Name, TransportProfileRealityTCPVision),
				fmt.Sprintf("run `xraykeeper server ha-apply %s` first", facts.Entry), append(params, "routed")...)
		}
	}
	if facts.Delivery && s.IsTransportProfileEnabled(TransportProfileTLSSelfSNIWeb) && !after.IsTransportProfileEnabled(TransportProfileTLSSelfSNIWeb) {
		add(ReasonDeliveryRequires, false, fmt.Sprintf("%s delivers subscriptions, which needs %s: delivery stops and the next deploy is refused", s.Name, TransportProfileTLSSelfSNIWeb),
			fmt.Sprintf("turn delivery off with `xraykeeper server delivery %s --disable`, or keep the profile", s.Name), "profile", TransportProfileTLSSelfSNIWeb)
	}
	return reasons
}

// WithProfileChange returns the server as the change saves it, without a check. A new default profile
// replaces the one that needs the same port.
func (s Server) WithProfileChange(change ProfileChange, profile string) Server {
	profile = NormalizeTransportProfile(profile)
	profiles := s.NormalizedEnabledProfiles()
	primary := s.NormalizedPrimaryProfile()
	switch change {
	case ProfileEnable:
		profiles = append(profiles, profile)
	case ProfileDisable:
		profiles = slices.DeleteFunc(profiles, func(name string) bool { return name == profile })
	case ProfileMakeDefault:
		primary = profile
		profiles = slices.DeleteFunc(profiles, func(name string) bool {
			return conflictOn443(name, profile) || name == TransportProfileXHTTPTLS && profile == TransportProfileRealityTCPVision
		})
	}
	s.PrimaryProfile, s.EnabledProfiles = primary, EnabledProfilesCSV(primary, strings.Join(profiles, ","))
	return s
}

func conflictOn443(a, b string) bool {
	holds := func(name string) bool {
		return name == TransportProfileRealityTCPVision || name == TransportProfileTLSSelfSNIWeb
	}
	return a != b && holds(a) && holds(b)
}

func vpnOnly(profile string) bool {
	return profile == TransportProfileVLESSEncXHTTP || profile == TransportProfileHysteria2
}

func needsCertificate(profile string) bool {
	return profile == TransportProfileTLSSelfSNIWeb || profile == TransportProfileHysteria2
}

// DeployedProfiles is what a server runs since its last verified deploy.
type DeployedProfiles struct {
	Known   bool
	Primary string
	Enabled []string
}
