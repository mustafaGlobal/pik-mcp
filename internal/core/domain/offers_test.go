package domain

import (
	"math"
	"strings"
	"testing"
)

func TestCreateOfferInputValidate(t *testing.T) {
	cases := []struct {
		name    string
		in      CreateOfferInput
		wantErr string
	}{
		{"ok", CreateOfferInput{ConversationID: 5, Price: 120.5}, ""},
		{"zero conversation", CreateOfferInput{ConversationID: 0, Price: 10}, "conversation_id must be positive"},
		{"negative conversation", CreateOfferInput{ConversationID: -3, Price: 10}, "conversation_id must be positive"},
		{"zero price", CreateOfferInput{ConversationID: 5, Price: 0}, "price must be positive"},
		{"negative price", CreateOfferInput{ConversationID: 5, Price: -1}, "price must be positive"},
		{"nan price", CreateOfferInput{ConversationID: 5, Price: math.NaN()}, "price must be a finite number"},
		{"inf price", CreateOfferInput{ConversationID: 5, Price: math.Inf(1)}, "price must be a finite number"},
		{"huge price", CreateOfferInput{ConversationID: 5, Price: MaxOfferPrice + 1}, "price must not exceed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.in.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestNormalizeOfferStatus(t *testing.T) {
	cases := map[string]string{
		"pending":           OfferStatusPending,
		"Na čekanju":        OfferStatusPending,
		"waiting":           OfferStatusPending,
		"accepted":          OfferStatusAccepted,
		"Prihvaćena":        OfferStatusAccepted,
		"prihvacena":        OfferStatusAccepted,
		"declined":          OfferStatusDeclined,
		"rejected":          OfferStatusDeclined,
		"Odbijena":          OfferStatusDeclined,
		"expired":           OfferStatusExpired,
		"cancelled":         OfferStatusCancelled,
		"":                  OfferStatusUnknown,
		"1":                 OfferStatusUnknown,
		"unaccepted":        OfferStatusUnknown, // whole tokens only, never substrings
		"accepted declined": OfferStatusUnknown, // ambiguous
		"not accepted":      OfferStatusUnknown, // negation is ambiguous
	}
	for raw, want := range cases {
		if got := NormalizeOfferStatus(raw); got != want {
			t.Errorf("NormalizeOfferStatus(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestOfferDecisionValidate(t *testing.T) {
	if err := ValidateOfferDecision(OfferDecisionAccept); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := ValidateOfferDecision(OfferDecisionDecline); err != nil {
		t.Fatalf("decline: %v", err)
	}
	if err := ValidateOfferDecision("counter"); err == nil {
		t.Fatal("expected unknown decision to fail")
	}
}
