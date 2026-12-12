package service

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

func TestIsBlockedWebhookAddrReservedAndEmbedded(t *testing.T) {
	for _, tc := range []struct {
		addr    string
		blocked bool
	}{
		{"8.8.8.8", false},
		{"2606:4700::1111", false},
		{"0.1.2.3", true},
		{"192.0.0.8", true},
		{"198.18.0.1", true},
		{"255.255.255.255", true},
		{"240.0.0.1", true},
		{"2001:db8::1", true},
		{"100::1", true},
		{"64:ff9b::7f00:1", true},   // NAT64 of 127.0.0.1
		{"64:ff9b::a00:1", true},    // NAT64 of 10.0.0.1
		{"64:ff9b::808:808", false}, // NAT64 of 8.8.8.8
		{"64:ff9b:1::1", true},
		{"2002:7f00:1::", true},    // 6to4 of 127.0.0.1
		{"2002:c0a8:101::1", true}, // 6to4 of 192.168.1.1
		{"2002:808:808::1", false}, // 6to4 of 8.8.8.8
		{"::ffff:10.0.0.1", true},
		{"fd00::1", true},
	} {
		if got := isBlockedWebhookAddr(netip.MustParseAddr(tc.addr)); got != tc.blocked {
			t.Errorf("isBlockedWebhookAddr(%s) = %v, want %v", tc.addr, got, tc.blocked)
		}
	}
}

func TestValidateWebhookURLWithPolicy(t *testing.T) {
	for _, tc := range []struct {
		url          string
		allowPrivate bool
		ok           bool
	}{
		{"https://hooks.example.com/x", false, true},
		{"https://127.0.0.1/x", false, false},
		{"http://hooks.example.com/x", false, false},
		{"https://127.0.0.1/x", true, true},
		{"http://192.168.1.10:8080/ntfy", true, true},
		{"ftp://192.168.1.10/x", true, false},
		{"file:///etc/passwd", true, false},
		{"https:///nohost", true, false},
		{"", true, false},
	} {
		_, err := ValidateWebhookURLWithPolicy(tc.url, tc.allowPrivate)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateWebhookURLWithPolicy(%q, %v) err = %v, want ok=%v", tc.url, tc.allowPrivate, err, tc.ok)
		}
	}
	if NewWebhookHTTPClient(true) == nil || NewWebhookHTTPClient(false) == nil {
		t.Fatal("nil client")
	}
}

func TestWatchStoresForSameFileShareLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watches.json")
	a, b := NewWatchStore(path), NewWatchStore(filepath.Join(dir, ".", "watches.json"))
	if a.mu != b.mu {
		t.Fatal("stores for the same file must share a mutex")
	}
	if NewWatchStore(filepath.Join(dir, "other.json")).mu == a.mu {
		t.Fatal("stores for different files must not share a mutex")
	}

	t.Chdir(dir)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if NewWatchStore("watches.json").mu != NewWatchStore(filepath.Join(cwd, "watches.json")).mu {
		t.Fatal("relative and absolute paths to one file must share a mutex")
	}
}
