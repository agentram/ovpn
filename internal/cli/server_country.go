package cli

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"ovpn/internal/model"
)

// countryLookupTimeout bounds the whole lookup, which tries every source in turn.
const countryLookupTimeout = 25 * time.Second

// countrySources tell a caller which country its address belongs to. The server asks for
// itself, so the request carries nothing about the workspace and shows the address that
// client traffic leaves from.
var countrySources = []string{
	"https://www.cloudflare.com/cdn-cgi/trace",
	"https://ipinfo.io/country",
	"https://api.country.is",
}

// countryAnswer matches the three answers: loc=DE, a bare DE and {"country":"DE"}.
var countryAnswer = regexp.MustCompile(`(?m)^(?:loc=)?([A-Z]{2})\s*$|"country"\s*:\s*"([A-Z]{2})"`)

func countryLookupScript() string {
	return `for url in ` + strings.Join(countrySources, " ") + `; do
echo "source $url"
curl -fsS --proto '=https' --max-time 5 "$url" 2>/dev/null | head -c 4096 || true
echo
done`
}

// parseCountryLookup returns the first valid country code in the lookup output.
func parseCountryLookup(output string) string {
	for _, match := range countryAnswer.FindAllStringSubmatch(output, -1) {
		if code := match[1] + match[2]; model.ValidateCountry(code) == nil {
			return code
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
		a.log().Debug("server country not detected", "server", srv.Name, "error", err)
		fmt.Fprintf(a.output(), "country of %s: not detected, so client profiles may show no flag; set it with `ovpn server set-country %s <code>`\n", srv.Name, srv.Name)
		return
	}
	fmt.Fprintf(a.output(), "country of %s: %s\n", srv.Name, countryText(code))
}
