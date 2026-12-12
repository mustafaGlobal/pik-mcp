package pik

import (
	"encoding/json"
	"testing"
)

func TestRawJSONHelpers(t *testing.T) {
	floats := map[string]*float64{
		`null`: nil, `""`: nil, `"abc"`: nil, `12`: fp(12), `"12,5 KM"`: fp(12.5),
		`"1.000"`: fp(1000), `"12.5"`: fp(12.5), `"2.500,00"`: fp(2500),
	}
	for in, want := range floats {
		got := jsonFloat(json.RawMessage(in))
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("jsonFloat(%s) = %v, want %v", in, got, want)
		}
	}
	times := map[string]string{
		`0`: "", `null`: "", `"0000-00-00 00:00:00"`: "", `"garbage"`: "",
		`"2026-07-01 12:00:00"`:       "2026-07-01T10:00:00Z",
		`"2026-01-15"`:                "2026-01-14T23:00:00Z",
		`"2026-07-01T12:00:00+02:00"`: "2026-07-01T10:00:00Z",
		`1796148964`:                  "2026-12-01T18:16:04Z",
		`1796148964000`:               "2026-12-01T18:16:04Z",
		`"1796148964"`:                "2026-12-01T18:16:04Z",
	}
	for in, want := range times {
		if got := jsonTimestamp(json.RawMessage(in)); got != want {
			t.Errorf("jsonTimestamp(%s) = %q, want %q", in, got, want)
		}
	}
	if jsonInt(json.RawMessage(`-3`)) != nil || jsonInt(json.RawMessage(`"x"`)) != nil || jsonInt(json.RawMessage(`0`)) != nil {
		t.Error("jsonInt must reject zero, negative and non-numeric values")
	}
	if c := jsonCount(json.RawMessage(`0`)); c == nil || *c != 0 {
		t.Error("jsonCount must keep 0")
	}
	if b := jsonBool(json.RawMessage(`1`)); b == nil || !*b {
		t.Error("jsonBool(1) must be true")
	}
	if jsonBool(json.RawMessage(`2`)) != nil {
		t.Error("jsonBool(2) must be unknown")
	}
	if got := jsonLabel(json.RawMessage(`{"title":"Top\u001b[0m"}`)); got != "Top[0m" {
		t.Errorf("jsonLabel object = %q", got)
	}
	urls := map[string]string{
		"https://olx.ba/x":   "https://olx.ba/x",
		"http://a.b/c":       "http://a.b/c",
		"javascript:alert()": "",
		"mailto:a@b.c":       "",
		"/relative":          "",
		"//evil.example/x":   "",
		"":                   "",
	}
	for in, want := range urls {
		if got := httpURL(in); got != want {
			t.Errorf("httpURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecodeDataList(t *testing.T) {
	cases := []struct {
		body      string
		wantItems int
		wantMeta  bool
		wantErr   bool
	}{
		{``, 0, false, false},
		{`null`, 0, false, false},
		{`[]`, 0, false, false},
		{`{"data":[]}`, 0, false, false},
		{`{"data":null,"meta":{"current_page":1,"last_page":1}}`, 0, true, false},
		{`{"data":[{"id":1},{"id":2}],"meta":{"current_page":1,"last_page":3,"per_page":2,"total":6}}`, 2, true, false},
		{`{"data":{"id":1}}`, 1, false, false},
		{`{"current_page":2,"last_page":2,"data":[{"id":1}]}`, 1, true, false},
		{`[{"id":1}]`, 1, false, false},
		{`"oops"`, 0, false, true},
	}
	for _, tc := range cases {
		items, meta, err := decodeDataList([]byte(tc.body))
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: err=%v", tc.body, err)
		}
		if tc.wantErr {
			continue
		}
		if items == nil || len(items) != tc.wantItems || (meta != nil) != tc.wantMeta {
			t.Fatalf("%s: items=%d meta=%+v", tc.body, len(items), meta)
		}
	}
}

func fp(f float64) *float64 { return &f }
