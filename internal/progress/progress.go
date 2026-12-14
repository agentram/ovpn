// Package progress reports the steps of a command as they start, retry and finish.
package progress

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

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
	if len(msg) > 240 {
		msg = msg[:240] + "..."
	}
	return msg
}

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
