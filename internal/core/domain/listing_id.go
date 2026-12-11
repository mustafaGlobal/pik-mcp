package domain

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	reArtikalIDFirst  = regexp.MustCompile(`(?:^|/)artikal/(\d+)(?:[/?#]|$)`)
	reArtikalSlugTail = regexp.MustCompile(`(?:^|/)artikal/[^/?#]*-(\d+)(?:[/?#]|$)`)
)

func matchArtikalID(s string) (int, bool) {
	trimmed := strings.TrimRight(s, "/")
	for _, re := range []*regexp.Regexp{reArtikalIDFirst, reArtikalSlugTail} {
		if m := re.FindStringSubmatch(trimmed); len(m) == 2 {
			if id, err := strconv.Atoi(m[1]); err == nil && id > 0 {
				return id, true
			}
		}
	}
	return 0, false
}

// ParseListingID extracts a positive numeric listing ID from either a bare
// integer ("79571154") or a PIK article URL
// ("https://olx.ba/artikal/79571154", "https://olx.ba/artikal/79571154/slug",
// "https://olx.ba/artikal/laptop-lenovo-i5-1235u-79571154").
func ParseListingID(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty listing ID or URL")
	}
	if id, err := strconv.Atoi(s); err == nil {
		if id <= 0 {
			return 0, fmt.Errorf("invalid listing ID %q: must be positive", raw)
		}
		return id, nil
	}

	// Accept scheme-less olx.ba/artikal/<id> or pik.ba/artikal/<id> as well as full http(s) URLs.
	candidate := s
	lowerCandidate := strings.ToLower(candidate)
	if !strings.Contains(candidate, "://") && (strings.Contains(lowerCandidate, "olx.ba/") || strings.Contains(lowerCandidate, "pik.ba/")) {
		candidate = "https://" + candidate
	}
	if u, err := url.Parse(candidate); err == nil && (u.Scheme != "" || strings.HasPrefix(u.Path, "/artikal/")) {
		if u.Host != "" && !IsPIKHost(u.Hostname()) {
			return 0, fmt.Errorf("unsupported URL host %q (expected olx.ba or pik.ba)", u.Host)
		}
		if id, ok := matchArtikalID(u.Path); ok {
			return id, nil
		}
	}
	if id, ok := matchArtikalID(s); ok {
		return id, nil
	}
	return 0, fmt.Errorf("invalid listing ID or PIK URL %q", raw)
}

// IsPIKHost reports whether host (without port) is olx.ba or pik.ba, or a
// subdomain of either, compared case-insensitively.
func IsPIKHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, base := range []string{"olx.ba", "pik.ba"} {
		if h == base || strings.HasSuffix(h, "."+base) {
			return true
		}
	}
	return false
}
