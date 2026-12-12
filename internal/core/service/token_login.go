package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// MaxPikTokenLength caps a pasted PIK bearer token. Real tokens are far
// shorter; the cap only stops a whole page or log dump from being sent to PIK.
const MaxPikTokenLength = 4096

// TokenProblem classifies why a pasted PIK token was not accepted, so the CLI
// and the MCP consent page can show the same actionable guidance.
type TokenProblem string

const (
	TokenProblemNone        TokenProblem = ""
	TokenProblemMissing     TokenProblem = "missing"
	TokenProblemMalformed   TokenProblem = "malformed"
	TokenProblemRejected    TokenProblem = "rejected"
	TokenProblemBlocked     TokenProblem = "blocked"
	TokenProblemRateLimited TokenProblem = "rate_limited"
	TokenProblemUnreachable TokenProblem = "unreachable"
	TokenProblemOther       TokenProblem = "other"
)

// TokenError is a token problem with a user-facing explanation. It wraps the
// underlying PIK error (when any) so callers can still use errors.Is.
type TokenError struct {
	Problem TokenProblem
	Message string
	Err     error
}

func (e *TokenError) Error() string { return e.Message }

func (e *TokenError) Unwrap() error { return e.Err }

// NormalizePikToken cleans a pasted PIK bearer token and rejects values that
// cannot be a token, before any HTTP call is made. It accepts the token alone,
// "Bearer <token>", a whole "Authorization: Bearer <token>" header line, and
// values wrapped in matching quotes. It never includes the token in errors.
func NormalizePikToken(raw string) (string, error) {
	tok := strings.TrimSpace(raw)
	if len(tok) >= len("authorization:") && strings.EqualFold(tok[:len("authorization:")], "authorization:") {
		tok = strings.TrimSpace(tok[len("authorization:"):])
	}
	tok = trimMatchingQuotes(tok)
	if len(tok) >= 7 && strings.EqualFold(tok[:7], "bearer ") {
		tok = strings.TrimSpace(tok[7:])
	}
	tok = trimMatchingQuotes(tok)
	if strings.EqualFold(tok, "bearer") {
		tok = ""
	}
	if tok == "" {
		return "", &TokenError{Problem: TokenProblemMissing, Message: "PIK token is required"}
	}
	if len(tok) > MaxPikTokenLength {
		return "", &TokenError{
			Problem: TokenProblemMalformed,
			Message: fmt.Sprintf("this does not look like a PIK token (longer than %d characters); copy only the value after \"Bearer \"", MaxPikTokenLength),
		}
	}
	if !utf8.ValidString(tok) {
		return "", &TokenError{Problem: TokenProblemMalformed, Message: "this does not look like a PIK token (it contains invalid characters); copy only the value after \"Bearer \""}
	}
	for _, r := range tok {
		if r <= ' ' || r == 0x7f || r > '~' {
			return "", &TokenError{
				Problem: TokenProblemMalformed,
				Message: "this does not look like a PIK token (it contains spaces or non-ASCII characters); copy only the value after \"Bearer \", on one line",
			}
		}
	}
	return tok, nil
}

func trimMatchingQuotes(s string) string {
	if len(s) >= 2 {
		first, last := s[0], s[len(s)-1]
		if (first == '"' && last == '"') || (first == '\'' && last == '\'') || (first == '`' && last == '`') {
			return strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

// ExplainTokenError turns a PIK verification error into a TokenError whose
// message tells the user what to do next. token, when non-empty, is redacted
// from any upstream detail that is echoed. A nil error returns nil.
func ExplainTokenError(err error, token string) *TokenError {
	if err == nil {
		return nil
	}
	var te *TokenError
	if errors.As(err, &te) {
		return te
	}
	status := 0
	var apiErr *port.APIError
	if errors.As(err, &apiErr) {
		status = apiErr.Status
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return &TokenError{Problem: TokenProblemUnreachable, Err: err,
			Message: "could not reach PIK to check the token before the request timed out; try again"}
	case errors.Is(err, port.ErrUnauthorized) || status == http.StatusUnauthorized:
		return &TokenError{Problem: TokenProblemRejected, Err: err,
			Message: "PIK rejected this token: it has expired, was revoked (for example by signing out on olx.ba), or was copied incompletely. Sign in to olx.ba again and copy a fresh token"}
	case errors.Is(err, port.ErrBlocked) || status == http.StatusForbidden:
		return &TokenError{Problem: TokenProblemBlocked, Err: err,
			Message: "PIK refused this account (HTTP 403); it may be blocked or suspended. Check that you can use olx.ba in the browser with the same account"}
	case errors.Is(err, port.ErrRateLimited) || status == http.StatusTooManyRequests:
		return &TokenError{Problem: TokenProblemRateLimited, Err: err,
			Message: "PIK is limiting requests right now; wait a minute and try the same token again"}
	case errors.Is(err, port.ErrServerError) || status >= 500:
		return &TokenError{Problem: TokenProblemUnreachable, Err: err,
			Message: "PIK had a server error while checking the token; try again in a few minutes"}
	case status == 0 && !errors.Is(err, port.ErrNotFound) && !errors.Is(err, port.ErrValidation):
		return &TokenError{Problem: TokenProblemUnreachable, Err: err,
			Message: "could not reach PIK to check the token: " + sanitizeTokenErrorDetail(err.Error(), token)}
	default:
		return &TokenError{Problem: TokenProblemOther, Err: err,
			Message: "PIK could not verify this token: " + sanitizeTokenErrorDetail(err.Error(), token)}
	}
}

// sanitizeTokenErrorDetail strips control characters and caps the length of
// an upstream error message before it is shown to the user.
func sanitizeTokenErrorDetail(s, token string) string {
	if token = strings.TrimSpace(token); token != "" {
		s = strings.ReplaceAll(s, token, "[token]")
	}
	var b strings.Builder
	for _, r := range s {
		if r < ' ' || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	const maxRunes = 300
	if utf8.RuneCountInString(out) > maxRunes {
		out = string([]rune(out)[:maxRunes]) + "…"
	}
	return out
}
