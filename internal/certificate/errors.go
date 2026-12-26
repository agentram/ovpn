package certificate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/acme"
)

// Codes of failures. internal/errtext has the texts for people.
const (
	CodeNotManaged = "CERTIFICATE_NOT_MANAGED"
	CodeTerms      = "CERTIFICATE_TERMS_REQUIRED"
	// CodeTermsChanged means that --accept-terms was not enough.
	CodeTermsChanged  = "CERTIFICATE_TERMS_CHANGED"
	CodeDNS           = "CERTIFICATE_DOMAIN_ELSEWHERE"
	CodePortBusy      = "CERTIFICATE_PORT_BUSY"
	CodePortClosed    = "CERTIFICATE_PORT_CLOSED"
	CodeWrongAnswer   = "CERTIFICATE_WRONG_ANSWER"
	CodeRateLimited   = "CERTIFICATE_RATE_LIMITED"
	CodeCAA           = "CERTIFICATE_CAA"
	CodeNoAuthority   = "CERTIFICATE_AUTHORITY_UNREACHABLE"
	CodeRefused       = "CERTIFICATE_REFUSED"
	CodeFailed        = "CERTIFICATE_FAILED"
	problemNamespace  = "urn:ietf:params:acme:error:"
	maxDetail         = 600
	fallbackRetryTime = 6 * time.Hour
	maxRetryTime      = 48 * time.Hour
)

// Error is a failure with a stable code.
type Error struct {
	ErrorCode, Detail string
	// RetryAfter is how long the authority asks to wait; zero when it does not say.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Detail }

// Code names the cause for other programs.
func (e *Error) Code() string { return e.ErrorCode }

func fail(code, format string, args ...any) *Error {
	return &Error{ErrorCode: code, Detail: printable(fmt.Sprintf(format, args...))}
}

// printable keeps text of an authority readable and harmless in a terminal.
func printable(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, text)
	if runes := []rune(text); len(runes) > maxDetail {
		return string(runes[:maxDetail]) + "..."
	}
	return text
}

// termsLink is the page where the authority explains what the operator has to do.
func termsLink(problem *acme.Error) string {
	if problem.Instance != "" {
		return problem.Instance
	}
	for _, link := range problem.Header.Values("Link") {
		if target, rest, ok := strings.Cut(link, ">"); ok && strings.Contains(rest, "terms-of-service") {
			return strings.TrimPrefix(strings.TrimSpace(target), "<")
		}
	}
	return ""
}

var problemCodes = map[string]string{
	"dns":                CodeDNS,
	"connection":         CodePortClosed,
	"unauthorized":       CodeWrongAnswer,
	"incorrectResponse":  CodeWrongAnswer,
	"rateLimited":        CodeRateLimited,
	"caa":                CodeCAA,
	"userActionRequired": CodeTerms,
}

// classify turns an error of the ACME client into one with a code. checked tells that the
// authority had started to look at the server, so its words are about the server.
func classify(err error, checked bool) *Error {
	var own *Error
	if errors.As(err, &own) {
		return own
	}
	var problem *acme.Error
	var authorization *acme.AuthorizationError
	var order *acme.OrderError
	switch {
	case errors.As(err, &authorization):
		for _, inner := range authorization.Errors {
			if errors.As(inner, &problem) {
				break
			}
		}
	case errors.As(err, &order):
		problem = order.Problem
	default:
		errors.As(err, &problem)
	}
	if problem != nil {
		kind := strings.TrimPrefix(problem.ProblemType, problemNamespace)
		code := problemCodes[kind]
		switch {
		case code == "", kind == "unauthorized" && !checked:
			code = CodeRefused
		}
		if problem.StatusCode >= 500 && !checked {
			code = CodeNoAuthority
		}
		detail := problem.Detail
		for _, sub := range problem.Subproblems {
			detail += "; " + sub.Detail
		}
		if strings.Trim(detail, "; ") == "" {
			detail = err.Error()
		}
		if link := termsLink(problem); link != "" && code == CodeTerms {
			detail += "; see " + link
		}
		out := fail(code, "the authority answered: %s", detail)
		out.RetryAfter, _ = acme.RateLimit(problem)
		return out
	}
	switch {
	case authorization != nil || order != nil:
		return fail(CodeRefused, "%v", err)
	case errors.Is(err, acme.ErrNoAccount):
		return fail(CodeTerms, "the authority does not know the account of this server any more")
	case errors.Is(err, context.DeadlineExceeded) && checked:
		return fail(CodeNoAuthority, "the authority did not finish its check in time")
	}
	return fail(CodeNoAuthority, "%v", err)
}
