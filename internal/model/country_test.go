package model

import (
	"strings"
	"testing"
)

func TestCountry(t *testing.T) {
	if got := len(strings.Fields(countryCodes)); got != 249 {
		t.Fatalf("%d country codes, want 249", got)
	}
	if got := CountryFlag("DE"); got != "🇩🇪" {
		t.Fatalf("flag %q", got)
	}
	for code, valid := range map[string]bool{"": true, "DE": true, "ZW": true, "de": false, "XX": false, "D": false, "DEU": false, "E ": false, " D": false} {
		if err := ValidateCountry(code); (err == nil) != valid {
			t.Errorf("%q: %v", code, err)
		}
		if !valid && CountryFlag(code) != "" {
			t.Errorf("flag for invalid code %q", code)
		}
	}
	if NormalizeCountry(" de ") != "DE" {
		t.Fatal("code not normalized")
	}
}
