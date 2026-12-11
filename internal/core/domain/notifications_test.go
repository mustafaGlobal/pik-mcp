package domain

import (
	"strings"
	"testing"
)

func TestValidateNotificationID(t *testing.T) {
	got, err := ValidateNotificationID(" 0F8FAD5B-D9CB-469F-A165-70867728950E ")
	if err != nil || got != "0F8FAD5B-D9CB-469F-A165-70867728950E" {
		t.Fatalf("valid UUID: got %q, %v", got, err)
	}
	for _, bad := range []string{
		"12345",
		"",
		"https://olx.ba/artikal/79571154",
		"0f8fad5b-d9cb-469f-a165-70867728950", // one digit short
	} {
		if _, err := ValidateNotificationID(bad); err == nil || !strings.Contains(err.Error(), "must be a UUID") {
			t.Errorf("ValidateNotificationID(%q) err = %v, want 'must be a UUID'", bad, err)
		}
	}
}
