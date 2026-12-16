package pik

// Tolerant JSON helpers for OLX.ba payloads whose exact shape could not be
// verified live. Every helper treats null, empty, zero and garbage as
// "unknown" (nil or "") instead of failing the whole decode.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// jsonObject decodes raw as an object, or returns nil.
func jsonObject(raw json.RawMessage) map[string]json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil {
		return nil
	}
	return obj
}

// jsonFirst returns the first key of obj whose value is present and not null.
func jsonFirst(obj map[string]json.RawMessage, keys ...string) json.RawMessage {
	for _, k := range keys {
		v := bytes.TrimSpace(obj[k])
		if len(v) > 0 && !bytes.Equal(v, []byte("null")) {
			return v
		}
	}
	return nil
}

// jsonString decodes a JSON string (trimmed) or returns "".
func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(bytes.TrimSpace(raw), &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// jsonInt decodes a positive integer given as a JSON number or numeric
// string; null, zero, negative and garbage are nil (unknown).
func jsonInt(raw json.RawMessage) *int {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	s := string(trimmed)
	if trimmed[0] == '"' {
		s = jsonString(trimmed)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return nil
	}
	return &n
}

// jsonCount decodes a non-negative integer (0 is meaningful); null and
// garbage are nil.
func jsonCount(raw json.RawMessage) *int {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	s := string(trimmed)
	if trimmed[0] == '"' {
		s = jsonString(trimmed)
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		// A whole-number float such as 13.0.
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil || f != math.Trunc(f) || f > math.MaxInt32 {
			return nil
		}
		n = int(f)
	}
	if n < 0 {
		return nil
	}
	return &n
}

// jsonCountOrLen is jsonCount, or the length of a JSON array.
func jsonCountOrLen(raw json.RawMessage) *int {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var items []json.RawMessage
		if json.Unmarshal(trimmed, &items) != nil {
			return nil
		}
		n := len(items)
		return &n
	}
	return jsonCount(raw)
}

var jsonThousandsDots = regexp.MustCompile(`^\d{1,3}(\.\d{3})+$`)

// jsonFloat decodes a JSON number or a KM string such as "1.234,50 KM",
// "1.000" (one thousand) or "12.5"; null, empty and garbage are nil.
func jsonFloat(raw json.RawMessage) *float64 {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] != '"' {
		var f float64
		if json.Unmarshal(trimmed, &f) != nil {
			return nil
		}
		return &f
	}
	s := strings.TrimSpace(jsonString(trimmed))
	if u := strings.ToUpper(s); strings.HasSuffix(u, "KM") {
		s = s[:len(s)-2]
	} else if strings.HasPrefix(u, "KM") {
		s = s[2:]
	}
	s = strings.NewReplacer(" ", "", "\u00a0", "", "\u202f", "").Replace(s)
	if s == "" {
		return nil
	}
	lastComma, lastDot := strings.LastIndex(s, ","), strings.LastIndex(s, ".")
	switch {
	case lastComma >= 0 && lastDot > lastComma:
		// "1,234.50": comma groups thousands, dot is the decimal mark.
		s = strings.ReplaceAll(s, ",", "")
	case lastComma >= 0 || (jsonThousandsDots.MatchString(s) && !strings.HasPrefix(s, "0")):
		// "1.234,50", "12,5", "1.000": dot groups thousands.
		s = strings.ReplaceAll(s, ".", "")
		s = strings.ReplaceAll(s, ",", ".")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &f
}

// jsonBool decodes true/false, 1/0 and "1"/"0"/"true"/"false"; anything
// else is nil (unknown).
func jsonBool(raw json.RawMessage) *bool {
	trimmed := bytes.TrimSpace(raw)
	var v bool
	switch string(trimmed) {
	case "true", "1", `"1"`, `"true"`:
		v = true
	case "false", "0", `"0"`, `"false"`:
		v = false
	default:
		return nil
	}
	return &v
}

// jsonLabel turns a string, a number, or an object with a title/name/label
// into a display label with control characters stripped.
func jsonLabel(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	switch trimmed[0] {
	case '"':
		return cleanText(jsonString(trimmed))
	case '{':
		obj := jsonObject(trimmed)
		return cleanText(jsonString(jsonFirst(obj, "title", "name", "label")))
	default:
		var n json.Number
		if json.Unmarshal(trimmed, &n) == nil {
			return n.String()
		}
		return ""
	}
}

var sarajevoLocation = func() *time.Location {
	if loc, err := time.LoadLocation("Europe/Sarajevo"); err == nil {
		return loc
	}
	return time.FixedZone("CET", 3600)
}()

// jsonTimestamp normalizes Unix seconds/milliseconds, RFC3339 and
// Europe/Sarajevo "Y-m-d H:i:s" timestamps to UTC RFC3339. Zero, null and
// unparseable values become "" (never 1970).
func jsonTimestamp(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		s := jsonString(trimmed)
		if s == "" {
			return ""
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			if t.Unix() <= 0 {
				return ""
			}
			return t.UTC().Format(time.RFC3339)
		}
		for _, layout := range []string{
			"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02T15:04",
			"02.01.2006 15:04:05", "02.01.2006 15:04", "02.01.2006.", "02.01.2006", "2006-01-02",
		} {
			if t, err := time.ParseInLocation(layout, s, sarajevoLocation); err == nil {
				if t.Unix() <= 0 {
					return ""
				}
				return t.UTC().Format(time.RFC3339)
			}
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return jsonUnixToRFC3339(n)
		}
		return ""
	}
	var f float64
	if json.Unmarshal(trimmed, &f) != nil {
		return ""
	}
	return jsonUnixToRFC3339(int64(f))
}

func jsonUnixToRFC3339(n int64) string {
	if n <= 0 {
		return ""
	}
	if n >= 1_000_000_000_000 {
		return time.UnixMilli(n).UTC().Format(time.RFC3339)
	}
	return time.Unix(n, 0).UTC().Format(time.RFC3339)
}

// cleanText strips control characters (terminal escapes) from text that
// other OLX users can influence.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}

// httpURL keeps only absolute http(s) URLs with a host; javascript:, mailto:,
// relative and protocol-relative (//host) links become "".
func httpURL(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "//") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.String()
}

// pageMeta is the Laravel pagination block OLX.ba returns as "meta".
type pageMeta struct {
	CurrentPage int `json:"current_page"`
	LastPage    int `json:"last_page"`
	PerPage     int `json:"per_page"`
	Total       int `json:"total"`
}

// decodeDataList splits a payload into its list items and pagination meta.
// It accepts {"data": [...], "meta": {...}}, {"data": {...}} (one item), a
// bare array, a bare object, null and an empty body.
func decodeDataList(body []byte) ([]json.RawMessage, *pageMeta, error) {
	items := []json.RawMessage{}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return items, nil, nil
	}
	var meta *pageMeta
	if trimmed[0] == '{' {
		obj := jsonObject(trimmed)
		if obj == nil {
			return nil, nil, fmt.Errorf("invalid JSON object")
		}
		if m := jsonObject(obj["meta"]); m != nil {
			var pm pageMeta
			if b, err := json.Marshal(m); err == nil && json.Unmarshal(b, &pm) == nil {
				meta = &pm
			}
		} else if _, ok := obj["current_page"]; ok {
			var pm pageMeta
			if json.Unmarshal(trimmed, &pm) == nil {
				meta = &pm
			}
		}
		data, ok := obj["data"]
		if !ok {
			return append(items, trimmed), meta, nil
		}
		trimmed = bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return items, meta, nil
		}
		if trimmed[0] == '{' {
			return append(items, trimmed), meta, nil
		}
	}
	if trimmed[0] != '[' {
		return nil, nil, fmt.Errorf("unexpected JSON payload: want an object or array")
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return nil, nil, err
	}
	return append(items, arr...), meta, nil
}
