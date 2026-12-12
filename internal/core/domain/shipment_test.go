package domain

import "testing"

func TestParseTrackingNumber(t *testing.T) {
	ok := map[string]string{
		"EE123456785BA":      "EE123456785BA",
		" ee 123 456 785 ba": "EE123456785BA",
		"RR-123456785-BA":    "RR123456785BA",
		"CP000000005BA":      "CP000000005BA", // sum 0 -> check 11 -> 5
	}
	for in, want := range ok {
		got, err := ParseTrackingNumber(in)
		if err != nil || got != want {
			t.Fatalf("ParseTrackingNumber(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "EE123456786BA", "EE12345678BA", "1E123456785BA", "EE123456785B1", "EE1234567855BA", "ĚE123456785BA", "12345"} {
		if got, err := ParseTrackingNumber(in); err == nil {
			t.Fatalf("ParseTrackingNumber(%q) = %q, want error", in, got)
		}
	}
}
