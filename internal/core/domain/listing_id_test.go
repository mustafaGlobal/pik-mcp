package domain

import (
	"strings"
	"testing"
)

func TestParseListingIDFormats(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  int
	}{
		{name: "raw numeric", input: "79571154", want: 79571154},
		{name: "trimmed numeric", input: "  71902835 ", want: 71902835},
		{name: "canonical url", input: "https://olx.ba/artikal/71902835", want: 71902835},
		{name: "www trailing slash", input: "https://www.olx.ba/artikal/79571154/", want: 79571154},
		{name: "query string", input: "https://olx.ba/artikal/79571154?utm_source=chat&ref=1", want: 79571154},
		{name: "id then slug", input: "https://olx.ba/artikal/79571154/lenovo-thinkpad-l14", want: 79571154},
		{name: "slug then id", input: "https://olx.ba/artikal/laptop-lenovo-i5-1235u-12gen-14-256ssd-79571154", want: 79571154},
		{name: "slug then id with trailing slash and query", input: "https://www.olx.ba/artikal/laptop-lenovo-i5-1235u-12gen-14-256ssd-79571154/?utm_source=share", want: 79571154},
		{name: "schemeless slug url", input: "olx.ba/artikal/laptop-lenovo-79571154", want: 79571154},
		{name: "pik.ba canonical url", input: "https://pik.ba/artikal/71902835", want: 71902835},
		{name: "pik.ba schemeless url", input: "pik.ba/artikal/laptop-lenovo-79571154", want: 79571154},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseListingID(tc.input)
			if err != nil {
				t.Fatalf("ParseListingID(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("ParseListingID(%q) = %d, want %d", tc.input, got, tc.want)
			}
		})
	}
}

func TestParseListingIDInvalid(t *testing.T) {
	invalid := []string{
		"",
		"   ",
		"0",
		"-5",
		"https://example.com/artikal/79571154",
		"https://olx.ba/artikal/laptop-bez-broja",
		"not-an-id",
	}
	for _, in := range invalid {
		if id, err := ParseListingID(in); err == nil {
			t.Errorf("ParseListingID(%q) = %d, want error", in, id)
		}
	}
}

func TestStripHTMLRemovesDecorativeLines(t *testing.T) {
	raw := "<p>Lenovo ThinkPad L14 Gen 3</p><p>==================</p><p>Intel Core i5-1235U</p><p>******************</p><p>8GB DDR4 &amp; 256GB SSD</p>"
	got := StripHTML(raw)
	if strings.Contains(got, "====") || strings.Contains(got, "****") {
		t.Fatalf("expected decorative lines to be stripped, got %q", got)
	}
	if !strings.Contains(got, "Lenovo ThinkPad L14 Gen 3") || !strings.Contains(got, "8GB DDR4 & 256GB SSD") {
		t.Fatalf("expected content preserved, got %q", got)
	}
}

func TestDescriptionSnippet(t *testing.T) {
	long := "<p>Lenovo ThinkPad L14 Gen 3</p><p>==================</p><p>" +
		strings.Repeat("Intel Core i5-1235U 16GB DDR4 512GB NVMe SSD FHD ekran ", 10) + "</p>"
	got := DescriptionSnippet(long, 120)
	if len([]rune(got)) > 120 {
		t.Fatalf("snippet length %d exceeds max 120: %q", len([]rune(got)), got)
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("expected truncated snippet to end with ..., got %q", got)
	}
	if strings.Contains(got, "\n") || strings.Contains(got, "====") {
		t.Fatalf("expected single-line clean snippet, got %q", got)
	}

	short := "<p>Kratak opis</p>"
	if got := DescriptionSnippet(short, 280); got != "Kratak opis" {
		t.Fatalf("short snippet = %q, want %q", got, "Kratak opis")
	}
}

func TestIsPIKHost(t *testing.T) {
	for host, want := range map[string]bool{
		"olx.ba": true, "www.olx.ba": true, "PIK.BA": true, "m.pik.ba.": true,
		"notolx.ba": false, "olx.ba.evil.example": false, "example.com": false, "": false,
	} {
		if got := IsPIKHost(host); got != want {
			t.Errorf("IsPIKHost(%q) = %v, want %v", host, got, want)
		}
	}
	if _, err := ParseListingID("https://olx.ba.evil.example/artikal/79571154"); err == nil {
		t.Error("ParseListingID accepted a look-alike host")
	}
}
