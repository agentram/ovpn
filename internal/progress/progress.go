// Package progress reports the steps of a command as they start, retry and finish.
package progress

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"ovpn/internal/logx"
	"ovpn/internal/operations/api"
)

// Event states.
const (
	Started   = "started"
	Retrying  = "retrying"
	Succeeded = "succeeded"
	Failed    = "failed"
)

// Event is one step event.
type Event = api.Progress

// Reporter receives step events. It must be safe for concurrent use.
type Reporter func(Event)

type key struct{}

// With returns ctx whose reporters also include r. Reporters added earlier still run.
func With(ctx context.Context, r Reporter) context.Context {
	if r == nil {
		return ctx
	}
	if parent := From(ctx); parent != nil {
		next := r
		r = func(e Event) { next(e); parent(e) }
	}
	return context.WithValue(ctx, key{}, r)
}

// From returns the reporter carried by ctx, or nil.
func From(ctx context.Context) Reporter {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(key{}).(Reporter)
	return r
}

// Emit sends e to the reporters of ctx, stamping the time when it is unset.
func Emit(ctx context.Context, e Event) {
	r := From(ctx)
	if r == nil {
		return
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	r(e)
}

// Step reports the start and end of fn as one step on server.
func Step(ctx context.Context, server, step string, fn func() error) error {
	if From(ctx) == nil {
		return fn()
	}
	start := time.Now()
	Emit(ctx, Event{Server: server, Step: step, State: Started, At: start.UTC()})
	err := fn()
	e := Event{Server: server, Step: step, State: Succeeded, DurationMs: time.Since(start).Milliseconds()}
	if err != nil {
		e.State, e.Message = Failed, Message(err)
	}
	Emit(ctx, e)
	return err
}

// Retry reports that attempt of step failed with err and will run again.
func Retry(ctx context.Context, server, step string, attempt int, err error) {
	Emit(ctx, Event{Server: server, Step: step, State: Retrying, Attempt: attempt, Message: Message(err)})
}

// Message shortens an error for an event and removes secrets, identities and addresses.
func Message(err error) string {
	if err == nil {
		return ""
	}
	msg := logx.Sanitize(err.Error())
	msg = hostName.ReplaceAllStringFunc(msg, func(name string) string {
		if fileSuffix[strings.ToLower(name[strings.LastIndexByte(name, '.')+1:])] {
			return name
		}
		return "[host]"
	})
	msg = bareIPv6.ReplaceAllStringFunc(msg, func(value string) string {
		if strings.Contains(value, "::") || strings.Count(value, ":") >= 4 {
			return "[address]"
		}
		return value
	})
	if len(msg) > maxMessage {
		cut := maxMessage
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "..."
	}
	return msg
}

const maxMessage = 240

// Messages are shown to the operator and kept in the job journal, so server
// names stay and the addresses behind them go. Logged errors name hosts and
// IPv6 addresses that logx.Sanitize leaves when they are not bracketed.
var (
	hostName = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{1,62}\b`)
	bareIPv6 = regexp.MustCompile(`(?i)(?:\b[0-9a-f]{1,4})?(?::[0-9a-f]{0,4}){2,7}\b`)
	// Endings of file names that commands print, not domains.
	fileSuffix = map[string]bool{"json": true, "sh": true, "conf": true, "service": true, "yaml": true, "yml": true, "db": true, "key": true, "log": true, "dat": true, "txt": true, "gz": true, "tar": true, "zst": true, "pem": true, "go": true}
)

// Writer returns a reporter that prints one line per event to w.
func Writer(w io.Writer) Reporter {
	var mu sync.Mutex
	return func(e Event) {
		line := fmt.Sprintf("progress: %s", e.Step)
		if e.Server != "" {
			line += " server=" + e.Server
		}
		line += " " + e.State
		if e.Attempt > 0 {
			line += fmt.Sprintf(" attempt=%d", e.Attempt)
		}
		if e.State == Succeeded || e.State == Failed {
			line += fmt.Sprintf(" in %.2fs", float64(e.DurationMs)/1000)
		}
		if e.Message != "" {
			line += ": " + e.Message
		}
		mu.Lock()
		defer mu.Unlock()
		_, _ = fmt.Fprintln(w, line)
	}
}
