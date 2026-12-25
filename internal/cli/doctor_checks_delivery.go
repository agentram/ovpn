package cli

import (
	"fmt"
	"strings"
	"time"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

const deliveryCheckName = "Subscription delivery"

// deliveryProbePath is a subscription path that never matches a published bundle.
const deliveryProbePath = "/sub/probe/invalid"

// buildDeliveryProbeCommand requests the delivery routes over HTTPS on the node itself. The
// request resolves the server domain to loopback, so it passes through Xray, the web origin and
// the delivery service with the real certificate, independent of the operator's network.
func buildDeliveryProbeCommand(domain string) string {
	origin := "https://" + domain
	curl := "curl -sS --max-time 8 --resolve " + shellQuote(domain+":443:127.0.0.1")
	return strings.Join([]string{
		"set -u",
		fmt.Sprintf("h=$(%s -w '\\n%%{http_code}' %s 2>/dev/null)", curl, shellQuote(origin+"/health")),
		`echo "DELIVERY_HEALTH_CODE=$(printf '%s\n' "$h" | tail -n1)"`,
		`echo "DELIVERY_HEALTH_BODY=$(printf '%s\n' "$h" | head -n1)"`,
		fmt.Sprintf("s=$(%s -o /dev/null -D - -w 'PROBE_CODE=%%{http_code}' %s 2>/dev/null)", curl, shellQuote(origin+deliveryProbePath)),
		`echo "DELIVERY_SUB_CODE=$(printf '%s\n' "$s" | sed -n 's/^PROBE_CODE=//p')"`,
		`if printf '%s\n' "$s" | grep -qi '^ovpn-delivery-version: *1'; then echo DELIVERY_SUB_HEADER=1; else echo DELIVERY_SUB_HEADER=0; fi`,
	}, "; ")
}

// checkSubscriptionDelivery verifies that node-hosted subscription delivery answers through the
// web origin: the health route returns "ok" and an unknown subscription path returns the
// delivery service's own 404.
func (a *App) checkSubscriptionDelivery(runner *ssh.Runner, cfg ssh.Config, srv model.Server) doctor.Check {
	check := doctor.Check{
		Name:    deliveryCheckName,
		Status:  doctor.StatusPass,
		Message: "subscription delivery answers over HTTPS",
	}
	if err := validateDeliveryHost(srv); err != nil {
		check.Status = doctor.StatusFail
		check.Message = "subscription delivery is enabled but this server cannot host it"
		check.Details = []string{err.Error()}
		check.Hint = fmt.Sprintf("Enable the self-SNI profile and a server domain, or run `xraykeeper server delivery %s --disable`.", srv.Name)
		return check
	}
	res, err := a.execRemote(runner, cfg, 25*time.Second, buildDeliveryProbeCommand(strings.TrimSpace(srv.Domain)))
	if err != nil {
		check.Status = doctor.StatusWarn
		check.Message = "could not probe subscription delivery on the server"
		check.Details = []string{err.Error()}
		check.Hint = "Verify that curl is installed on the server, then rerun `xraykeeper doctor`."
		return check
	}
	kv := doctor.ParseKV(res.Stdout)
	healthCode := kvOr(kv, "DELIVERY_HEALTH_CODE", "000")
	subCode := kvOr(kv, "DELIVERY_SUB_CODE", "000")
	header := kvOr(kv, "DELIVERY_SUB_HEADER", "0")
	check.Details = []string{
		"health=" + healthCode,
		"unknown_subscription=" + subCode,
		"delivery_header=" + header,
	}
	healthOK := healthCode == "200" && strings.TrimSpace(kv["DELIVERY_HEALTH_BODY"]) == "ok"
	routeOK := subCode == "404" && header == "1"
	if healthOK && routeOK {
		return check
	}
	check.Status = doctor.StatusFail
	switch {
	case healthCode == "000":
		check.Message = "the web origin does not answer over HTTPS"
	case !healthOK:
		check.Message = "the web origin answers, but the delivery health route does not"
	default:
		check.Message = "the delivery health route answers, but subscription paths are not served by delivery"
	}
	check.Hint = fmt.Sprintf("Run `xraykeeper deploy %s` to recreate the web and delivery containers (a restarted web container can leave delivery detached), then rerun `xraykeeper doctor %s`.", srv.Name, srv.Name)
	return check
}
