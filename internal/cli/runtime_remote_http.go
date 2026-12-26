package cli

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/telegrambot"
	"xraykeeper/internal/util"
)

// remoteHTTPStatusMarker separates a response body from its HTTP status in curl output.
const remoteHTTPStatusMarker = "\nXRAYKEEPER_HTTP_STATUS:"

// fetchRemoteAgent calls an xraykeeper-agent endpoint on a server and returns the response body.
func (a *App) fetchRemoteAgent(srv model.Server, method, url string, payload any) ([]byte, error) {
	return a.fetchRemoteHTTP(srv, method, url, payload)
}

// fetchRemoteHTTP runs curl on the host over SSH to reach the loopback-bound agent, returning the response body or an error for non-2xx status.
func (a *App) fetchRemoteHTTP(srv model.Server, method, url string, payload any) ([]byte, error) {
	if a.remoteHTTPHook != nil {
		return a.remoteHTTPHook(srv, method, url, payload)
	}
	runner := a.newRunner("agent_http")
	cfg := sshFromServer(srv)
	cmd := buildAgentHTTPCommand(method, url, payload)
	a.log().Debug("calling remote agent endpoint", "server", srv.Name, "host", srv.Host, "method", method, "url", url, "has_payload", payload != nil)
	res, err := runner.Exec(a.ctx, cfg, cmd)
	if err != nil {
		return nil, fmt.Errorf("remote http call %s %s on %s failed: %w", method, url, srv.Host, err)
	}
	body, status, err := parseRemoteHTTPResponse(res.Stdout)
	if err != nil {
		return nil, fmt.Errorf("remote http call %s %s on %s returned invalid response: %w", method, url, srv.Host, err)
	}
	if status < 200 || status >= 300 {
		return nil, agentStatusError(srv, method, url, status, body)
	}
	return []byte(strings.TrimSpace(body)), nil
}

// agentError is an answer of the agent that is not a success.
type agentError struct {
	status int
	text   string
}

func (e *agentError) Error() string { return e.text }

// agentStatusError describes an answer that is not a success.
func agentStatusError(srv model.Server, method, url string, status int, body string) error {
	msg := strings.TrimSpace(body)
	if msg == "" {
		msg = httpStatusText(status)
	}
	if status == http.StatusUnauthorized {
		// A 401 is always an agent auth-token mismatch, not a transient runtime error. Spell out
		// the likely cause so the operator fixes the token/version skew instead of assuming a flake.
		return &agentError{status, fmt.Sprintf("remote http call %s %s on %s returned 401: %s; the xraykeeper-agent rejected the auth token — ensure this CLI and the deployed agent are the same xraykeeper version and run `xraykeeper deploy %s` to re-sync XRAYKEEPER_AGENT_TOKEN", method, url, srv.Host, msg, srv.Name)}
	}
	return &agentError{status, fmt.Sprintf("remote http call %s %s on %s returned %d: %s", method, url, srv.Host, status, msg)}
}

// agentTokenPrelude reads the agent token and port on the host into shell variables.
func agentTokenPrelude() string {
	return fmt.Sprintf("XRAYKEEPER_AGENT_TOKEN=$(sudo -n sed -n 's/^XRAYKEEPER_AGENT_TOKEN=//p' %[1]s/.env 2>/dev/null | head -n1); XRAYKEEPER_AGENT_PORT=$(sudo -n sed -n 's/^XRAYKEEPER_AGENT_HOST_PORT=//p' %[1]s/.env 2>/dev/null | head -n1); ", deploy.RemoteDir)
}

// agentShellURL quotes a URL for the shell of the server. The port of the agent comes from there,
// like the token: it is a setting of that server, not of this terminal.
func agentShellURL(url string) string {
	base := (&App{}).agentBaseURL()
	if path, ok := strings.CutPrefix(url, base+"/"); ok && !strings.ContainsAny(path, "\"$`\\") {
		return fmt.Sprintf(`"http://127.0.0.1:${XRAYKEEPER_AGENT_PORT:-%s}/%s"`, strings.TrimPrefix(base, "http://127.0.0.1:"), path)
	}
	return "'" + url + "'"
}

// buildAgentHTTPCommand builds the remote shell command that calls an xraykeeper-agent endpoint.
//
// The agent bearer token is read from the host-side .env that started the agent container, so the
// operator never has to keep it in local state and both sides always agree on the value. An empty
// token (older deploys, or auth disabled) sends a harmless empty bearer. JSON payloads are streamed
// via stdin to avoid shell-escaping bugs and to keep large bodies out of logs.
func buildAgentHTTPCommand(method, url string, payload any) string {
	tokenPrelude := agentTokenPrelude()
	if payload == nil {
		return tokenPrelude + fmt.Sprintf("curl --max-time 10 -sS -H \"Authorization: Bearer ${XRAYKEEPER_AGENT_TOKEN}\" -w '\\nXRAYKEEPER_HTTP_STATUS:%%{http_code}' -X %s %s", method, agentShellURL(url))
	}
	b, _ := json.Marshal(payload)
	return tokenPrelude + fmt.Sprintf("cat <<'JSON' | curl --max-time 10 -sS -H \"Authorization: Bearer ${XRAYKEEPER_AGENT_TOKEN}\" -w '\\nXRAYKEEPER_HTTP_STATUS:%%{http_code}' -X %s -H 'Content-Type: application/json' -d @- %s\n%s\nJSON", method, agentShellURL(url), string(b))
}

// maxBatchCommand keeps a batch below the 128 KiB that Linux allows for one argument.
const maxBatchCommand = 100 << 10

// agentPost is one call of postRemoteAgentAll.
type agentPost struct {
	path    string
	payload any
}

// postRemoteAgentAll makes several agent calls in one SSH session, one after another. It
// stops at the first call that fails, as separate calls would, and returns the number of
// calls that succeeded.
func (a *App) postRemoteAgentAll(srv model.Server, calls ...agentPost) (int, error) {
	oneByOne := func() (int, error) {
		for i, call := range calls {
			if _, err := a.fetchRemoteAgent(srv, http.MethodPost, a.agentURL(call.path), call.payload); err != nil {
				return i, err
			}
		}
		return len(calls), nil
	}
	if len(calls) == 1 || a.remoteHTTPHook != nil {
		return oneByOne()
	}
	urls := make([]string, len(calls))
	for i, call := range calls {
		urls[i] = a.agentURL(call.path)
	}
	cmd, err := buildAgentPostAllCommand(urls, calls)
	if err != nil {
		return 0, err
	}
	if len(cmd) > maxBatchCommand {
		return oneByOne()
	}
	res, execErr := a.newRunner("agent_http").Exec(a.ctx, sshFromServer(srv), cmd)
	for i, part := range splitRemoteHTTPResponses(res.Stdout, len(calls)) {
		body, status, err := parseRemoteHTTPResponse(part)
		if err != nil {
			if execErr != nil {
				err = execErr
			}
			return i, fmt.Errorf("remote http call POST %s on %s failed: %w", urls[i], srv.Host, err)
		}
		if status < 200 || status >= 300 {
			return i, agentStatusError(srv, http.MethodPost, urls[i], status, body)
		}
	}
	return len(calls), nil
}

// buildAgentPostAllCommand posts each payload in turn and ends after the first answer that
// is not a success. Payloads travel in here-documents, as in buildAgentHTTPCommand.
func buildAgentPostAllCommand(urls []string, calls []agentPost) (string, error) {
	var b strings.Builder
	b.WriteString(agentTokenPrelude())
	b.WriteString(`xraykeeper_post() { answer=$(curl --max-time 10 -sS -H "Authorization: Bearer ${XRAYKEEPER_AGENT_TOKEN}" -w '\nXRAYKEEPER_HTTP_STATUS:%{http_code}' -X POST -H 'Content-Type: application/json' -d @- "$1") || exit 1; printf '%s\n' "$answer"; case "$answer" in *XRAYKEEPER_HTTP_STATUS:2[0-9][0-9]) ;; *) exit 0;; esac; }`)
	for i, call := range calls {
		raw, err := json.Marshal(call.payload)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\nxraykeeper_post %s <<'JSON'\n%s\nJSON", agentShellURL(urls[i]), raw)
	}
	return b.String(), nil
}

// agentReply is the answer of one agent endpoint read by getRemoteAgentAll.
type agentReply struct {
	body []byte
	err  error
}

// getRemoteAgentAll reads several xraykeeper-agent endpoints over one SSH connection, because a
// connection can take seconds on a slow link. Replies follow the order of urls, and an
// endpoint that fails does not affect the others.
func (a *App) getRemoteAgentAll(srv model.Server, maxTime int, urls ...string) []agentReply {
	replies := make([]agentReply, len(urls))
	if a.remoteHTTPHook != nil {
		for i, url := range urls {
			replies[i].body, replies[i].err = a.remoteHTTPHook(srv, http.MethodGet, url, nil)
		}
		return replies
	}
	res, err := a.newRunner("agent_http").Exec(a.ctx, sshFromServer(srv), buildAgentGetAllCommand(maxTime, urls))
	// Answers received before an interruption are still valid.
	for i, part := range splitRemoteHTTPResponses(res.Stdout, len(urls)) {
		body, status, parseErr := parseRemoteHTTPResponse(part)
		switch {
		case parseErr != nil && err != nil:
			replies[i].err = fmt.Errorf("remote http call GET %s failed: %w", urls[i], err)
		case parseErr != nil:
			replies[i].err = fmt.Errorf("remote http call GET %s returned invalid response: %w (%s)", urls[i], parseErr, strings.TrimSpace(res.Stderr))
		case status < 200 || status >= 300:
			replies[i].err = agentStatusError(srv, http.MethodGet, urls[i], status, body)
		default:
			replies[i].body = []byte(strings.TrimSpace(body))
		}
	}
	return replies
}

// buildAgentGetAllCommand requests every URL in turn with one curl process. The time limit
// in seconds applies to each request. Failures are visible in the per-request status.
func buildAgentGetAllCommand(maxTime int, urls []string) string {
	quoted := make([]string, len(urls))
	for i, url := range urls {
		quoted[i] = agentShellURL(url)
	}
	return agentTokenPrelude() + fmt.Sprintf("curl --max-time %d -sS -H \"Authorization: Bearer ${XRAYKEEPER_AGENT_TOKEN}\" -w '\\nXRAYKEEPER_HTTP_STATUS:%%{http_code}\\n' %s || true", maxTime, strings.Join(quoted, " "))
}

// splitRemoteHTTPResponses returns count responses, each ending with its status marker.
// Missing responses are empty.
func splitRemoteHTTPResponses(raw string, count int) []string {
	parts := make([]string, count)
	for i := range parts {
		start := strings.Index(raw, remoteHTTPStatusMarker)
		if start < 0 {
			break
		}
		end := strings.Index(raw[start+len(remoteHTTPStatusMarker):], "\n")
		if end < 0 {
			break
		}
		end += start + len(remoteHTTPStatusMarker)
		parts[i], raw = raw[:end], raw[end+1:]
	}
	return parts
}

func parseRemoteHTTPResponse(raw string) (string, int, error) {
	idx := strings.LastIndex(raw, remoteHTTPStatusMarker)
	if idx < 0 {
		return "", 0, fmt.Errorf("missing HTTP status marker")
	}
	statusText := strings.TrimSpace(raw[idx+len(remoteHTTPStatusMarker):])
	status, err := strconv.Atoi(statusText)
	if err != nil {
		return "", 0, fmt.Errorf("invalid HTTP status %q", statusText)
	}
	if status <= 0 {
		return "", 0, fmt.Errorf("invalid HTTP status %d", status)
	}
	return raw[:idx], status, nil
}

func httpStatusText(status int) string {
	if text := strings.TrimSpace(http.StatusText(status)); text != "" {
		return text
	}
	return "HTTP error"
}

// agentHostPort returns the loopback port of the agent as this terminal knows it. Commands use the
// port in the .env of the server; see agentShellURL.
func (a *App) agentHostPort() string {
	return deploySettings{terminal: terminalSettings()}.port(setAgentPort)
}

// agentBaseURL returns the loopback base URL of the agent on the host.
func (a *App) agentBaseURL() string {
	return "http://127.0.0.1:" + a.agentHostPort()
}

// agentURL joins path onto the agent base URL.
func (a *App) agentURL(path string) string {
	return strings.TrimRight(a.agentBaseURL(), "/") + "/" + strings.TrimLeft(path, "/")
}

// telegramBotURL returns the URL of the bot on the server.
func (a *App) telegramBotURL(srv model.Server, path string) string {
	settings, err := a.settingsOf(srv)
	if err != nil {
		settings = deploySettings{terminal: terminalSettings()}
	}
	return "http://127.0.0.1:" + settings.port(setBotPort) + path
}

// telegramNotifyURL returns the bot notify endpoint URL on the host.
func (a *App) telegramNotifyURL(srv model.Server) string {
	return envOr("XRAYKEEPER_TELEGRAM_NOTIFY_URL", a.telegramBotURL(srv, "/notify"))
}

// sendTelegramNotifyEvent makes a best-effort delivery of a notify event when Telegram targets are configured.
func (a *App) sendTelegramNotifyEvent(srv model.Server, ev telegrambot.NotifyEvent) {
	if a.dryRun {
		return
	}
	// Telegram notifications are optional. Try best-effort delivery when either owner
	// or notify chat IDs are set for the server.
	settings, err := a.settingsOf(srv)
	if err != nil || len(util.ParseCSV(settings.get(setNotifyChatIDs))) == 0 && settings.get(setOwnerUserID) == "" {
		return
	}
	if strings.TrimSpace(ev.Event) == "" {
		return
	}
	if strings.TrimSpace(ev.Source) == "" {
		ev.Source = "xraykeeper-cli"
	}
	if strings.TrimSpace(ev.Status) == "" {
		ev.Status = "info"
	}
	if strings.TrimSpace(ev.Severity) == "" {
		ev.Severity = "info"
	}
	if err := progress.Step(a.ctx, srv.Name, "notify", func() error { return a.postRemoteNotifyBestEffort(srv, a.telegramNotifyURL(srv), ev) }); err != nil {
		a.log().Debug("telegram notify delivery skipped", "server", srv.Name, "event", ev.Event, "error", err)
	}
}

// postRemoteNotifyBestEffort POSTs a notify payload on the host via a temp file, ignoring delivery failures.
func (a *App) postRemoteNotifyBestEffort(srv model.Server, endpoint string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	remoteCmd := fmt.Sprintf(
		"set -e; payload_file=/tmp/xraykeeper-notify.json; printf '%%s' %q | base64 -d > \"$payload_file\"; curl -fsS -X POST -H 'Content-Type: application/json' --data @\"$payload_file\" %q >/dev/null 2>&1 || true; rm -f \"$payload_file\"",
		encoded,
		endpoint,
	)
	runner := a.newRunner("notify_http")
	_, err = runner.Exec(a.ctx, sshFromServer(srv), remoteCmd)
	return err
}

// uploadTelegramBotToken installs the Telegram bot token on the host with restrictive permissions.
func (a *App) uploadTelegramBotToken(srv model.Server, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("telegram bot token is required")
	}
	content := token + "\n"
	// The token travels on stdin and never appears in a command line.
	script := fmt.Sprintf("sudo install -m 700 -d %[1]s/monitoring/secrets; sudo install -m 600 -o \"$(id -u)\" -g \"$(id -g)\" \"$%[2]s\" %[1]s/monitoring/secrets/telegram_bot_token",
		deploy.RemoteDir, ssh.UploadVar)
	runner := a.newRunner("server.monitor.telegram_setup")
	if _, err := runner.ExecInput(a.ctx, sshFromServer(srv), ssh.UploadScript(util.SHA256Bytes([]byte(content)), script), strings.NewReader(content)); err != nil {
		return fmt.Errorf("install telegram bot token on %s: %w", srv.Host, err)
	}
	return nil
}

// waitForRemoteHTTPReady polls url until it responds successfully or the timeout elapses.
func (a *App) waitForRemoteHTTPReady(srv model.Server, url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		_, err := a.fetchRemoteHTTP(srv, "GET", url, nil)
		if err == nil {
			return nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			break
		}
		a.sleep(2 * time.Second)
	}
	if lastErr == nil {
		lastErr = errors.New("service did not become ready before timeout")
	}
	return lastErr
}

func (a *App) sleep(d time.Duration) {
	if a.sleepHook != nil {
		a.sleepHook(d)
		return
	}
	time.Sleep(d)
}
