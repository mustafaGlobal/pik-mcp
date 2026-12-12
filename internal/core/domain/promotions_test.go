package domain

import "testing"

func TestNormalizePromotionState(t *testing.T) {
	ok := map[string]string{"": "active", "Active": "active", " scheduled ": "scheduled", "FINISHED": "finished"}
	for in, want := range ok {
		got, err := NormalizePromotionState(in)
		if err != nil || got != want {
			t.Errorf("NormalizePromotionState(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"expired", "act", "all"} {
		if _, err := NormalizePromotionState(bad); err == nil {
			t.Errorf("NormalizePromotionState(%q) must fail", bad)
		}
	}
}

func TestValidatePromotionsPage(t *testing.T) {
	if p, err := ValidatePromotionsPage(0); err != nil || p != 1 {
		t.Fatalf("page 0 -> %d %v", p, err)
	}
	if p, err := ValidatePromotionsPage(MaxPromotionsPage); err != nil || p != MaxPromotionsPage {
		t.Fatalf("max page -> %d %v", p, err)
	}
	for _, bad := range []int{-1, MaxPromotionsPage + 1, int(^uint(0) >> 1)} {
		if _, err := ValidatePromotionsPage(bad); err == nil {
			t.Fatalf("page %d must fail", bad)
		}
	}
}
