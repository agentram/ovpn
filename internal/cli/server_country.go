package cli

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"xraykeeper/internal/model"
)

// countryLookupTimeout bounds the whole lookup, which tries every source in turn.
const countryLookupTimeout = 25 * time.Second

// countrySources tell a caller which country its address belongs to. The server asks for
// itself, so the request carries nothing about the workspace. An HA entry reports its own
// country, not the countries of its backends.
var countrySources = []string{
	"https://www.cloudflare.com/cdn-cgi/trace",
	"https://ipinfo.io/country",
	"https://api.country.is",
}

// countryAnswers match the answer of each source: loc=DE in a list, only DE, and JSON.
var countryAnswers = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^loc=([A-Z]{2})$`),
	regexp.MustCompile(`^\s*([A-Z]{2})\s*$`),
	regexp.MustCompile(`^\s*\{.*"country"\s*:\s*"([A-Z]{2})".*\}\s*$`),
}

func countryLookupScript() string {
	return `for url in ` + strings.Join(countrySources, " ") + `; do
echo "source $url"
curl -fsS --proto '=https' --max-time 5 "$url" 2>/dev/null | head -c 4096 || true
echo
done`
}

// parseCountryLookup returns the first valid country code in the lookup output.
func parseCountryLookup(output string) string {
	for i, url := range countrySources {
		_, answer, found := strings.Cut(output, "source "+url+"\n")
		if !found {
			continue
		}
		answer, _, _ = strings.Cut(answer, "\nsource ")
		if match := countryAnswers[i].FindStringSubmatch(answer); match != nil && model.ValidateCountry(match[1]) == nil {
			return match[1]
		}
	}
	return ""
}

func (a *App) lookupServerCountry(srv model.Server) (string, error) {
	res, err := a.execRemote(a.newRunner("server.country"), sshFromServer(srv), countryLookupTimeout, countryLookupScript())
	if err != nil {
		return "", err
	}
	code := parseCountryLookup(res.Stdout)
	if code == "" {
		return "", fmt.Errorf("no source told the country of %s", srv.Name)
	}
	return code, nil
}

// detectServerCountry fills in the country after a successful deploy. It runs on every
// install, which may be a new host, and otherwise only while the country is unknown. The
// country is cosmetic, so a failed lookup never fails the deploy.
func (a *App) detectServerCountry(srv model.Server, install bool) {
	if a.dryRun || srv.CountryManual || srv.Country != "" && !install {
		return
	}
	code, err := a.lookupServerCountry(srv)
	if err == nil {
		err = a.store.SetDetectedServerCountry(a.ctx, srv.ID, code)
	}
	if err != nil {
		if install && srv.Country != "" {
			// The host may be a new one, so an earlier answer may be wrong now.
			if err := a.store.SetDetectedServerCountry(a.ctx, srv.ID, ""); err != nil {
				a.log().Warn("old server country not cleared", "server", srv.Name, "error", err)
			}
		}
		a.log().Debug("server country not detected", "server", srv.Name, "error", err)
		fmt.Fprintf(a.output(), "country of %s: not detected, so client profiles may show no flag; set it with `xraykeeper server set-country %s <code>`\n", srv.Name, srv.Name)
		return
	}
	fmt.Fprintf(a.output(), "country of %s: %s\n", srv.Name, countryText(code))
}
