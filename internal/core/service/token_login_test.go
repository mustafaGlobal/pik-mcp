package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestNormalizePikToken(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		problem TokenProblem
	}{
		{name: "bare", in: "163|abcDEF123", want: "163|abcDEF123"},
		{name: "surrounding space and newline", in: "  163|abc\n", want: "163|abc"},
		{name: "bearer prefix", in: "Bearer 163|abc", want: "163|abc"},
		{name: "lowercase bearer", in: "bearer   163|abc", want: "163|abc"},
		{name: "whole header line", in: "Authorization: Bearer 163|abc", want: "163|abc"},
		{name: "header line any case", in: "authorization:bearer 163|abc", want: "163|abc"},
		{name: "double quoted", in: `"163|abc"`, want: "163|abc"},
		{name: "single quoted with bearer", in: `'Bearer 163|abc'`, want: "163|abc"},
		{name: "quoted after bearer", in: `Bearer "163|abc"`, want: "163|abc"},
		{name: "empty", in: "   ", problem: TokenProblemMissing},
		{name: "only bearer", in: "Bearer ", problem: TokenProblemMissing},
		{name: "only quotes", in: `""`, problem: TokenProblemMissing},
		{name: "inner space", in: "163|abc def", problem: TokenProblemMalformed},
		{name: "two lines", in: "163|abc\n163|def", problem: TokenProblemMalformed},
		{name: "tab", in: "163|a\tb", problem: TokenProblemMalformed},
		{name: "control char", in: "163|a\x01b", problem: TokenProblemMalformed},
		{name: "DEL", in: "163|a\x7fb", problem: TokenProblemMalformed},
		{name: "non-ascii", in: "163|ćevap", problem: TokenProblemMalformed},
		{name: "invalid utf8", in: "163|\xff\xfe", problem: TokenProblemMalformed},
		{name: "unmatched quote kept and accepted", in: `"163|abc`, want: `"163|abc`},
		{name: "too long", in: strings.Repeat("a", MaxPikTokenLength+1), problem: TokenProblemMalformed},
		{name: "max length ok", in: strings.Repeat("a", MaxPikTokenLength), want: strings.Repeat("a", MaxPikTokenLength)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizePikToken(tc.in)
			if tc.problem != TokenProblemNone {
				var te *TokenError
				if !errors.As(err, &te) || te.Problem != tc.problem {
					t.Fatalf("NormalizePikToken(%q) err=%v, want problem %q", tc.in, err, tc.problem)
				}
				if got != "" {
					t.Fatalf("expected empty token on error, got %q", got)
				}
				if len(tc.in) > 3 && strings.Contains(err.Error(), strings.TrimSpace(tc.in)) {
					t.Fatalf("error message echoes the input: %q", err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizePikToken(%q) unexpected error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizePikToken(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestExplainTokenError(t *testing.T) {
	if ExplainTokenError(nil, "x") != nil {
		t.Fatal("nil error must explain to nil")
	}
	cases := []struct {
		name    string
		err     error
		problem TokenProblem
		want    string
	}{
		{name: "sentinel 401", err: fmt.Errorf("verify token: %w", port.ErrUnauthorized), problem: TokenProblemRejected, want: "expired"},
		{name: "api error 401", err: &port.APIError{Status: 401, Err: port.ErrUnauthorized}, problem: TokenProblemRejected, want: "copy a fresh token"},
		{name: "api error 403", err: &port.APIError{Status: 403, Err: port.ErrBlocked}, problem: TokenProblemBlocked, want: "blocked"},
		{name: "429", err: &port.APIError{Status: 429, Err: port.ErrRateLimited}, problem: TokenProblemRateLimited, want: "wait a minute"},
		{name: "500", err: &port.APIError{Status: 502, Err: port.ErrServerError}, problem: TokenProblemUnreachable, want: "server error"},
		{name: "timeout", err: fmt.Errorf("get /me: %w", context.DeadlineExceeded), problem: TokenProblemUnreachable, want: "timed out"},
		{name: "network", err: errors.New("dial tcp: connection refused"), problem: TokenProblemUnreachable, want: "could not reach PIK"},
		{name: "404", err: &port.APIError{Status: 404, Err: port.ErrNotFound}, problem: TokenProblemOther, want: "could not verify"},
		{name: "already explained", err: &TokenError{Problem: TokenProblemMalformed, Message: "m"}, problem: TokenProblemMalformed, want: "m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			te := ExplainTokenError(tc.err, "")
			if te == nil || te.Problem != tc.problem {
				t.Fatalf("ExplainTokenError(%v) = %+v, want problem %q", tc.err, te, tc.problem)
			}
			if !strings.Contains(te.Message, tc.want) {
				t.Fatalf("message %q missing %q", te.Message, tc.want)
			}
			if te.Problem != TokenProblemMalformed && !errors.Is(te, tc.err) {
				t.Fatalf("explained error must wrap the original")
			}
		})
	}
}

func TestExplainTokenErrorRedactsAndSanitizes(t *testing.T) {
	err := errors.New("bad request for 163|secret-tok\nwith\x00control")
	te := ExplainTokenError(err, "163|secret-tok")
	if strings.Contains(te.Message, "secret-tok") {
		t.Fatalf("token leaked into message: %q", te.Message)
	}
	if !strings.Contains(te.Message, "[token]") {
		t.Fatalf("expected redaction marker, got %q", te.Message)
	}
	if strings.ContainsAny(te.Message, "\n\x00") {
		t.Fatalf("control characters not stripped: %q", te.Message)
	}
	long := ExplainTokenError(errors.New(strings.Repeat("x", 1000)), "")
	if n := len([]rune(long.Message)); n > 400 {
		t.Fatalf("detail not capped: %d runes", n)
	}
}
