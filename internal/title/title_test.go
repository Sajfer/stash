package title

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/text" {
			w.Header().Set("Content-Type", "text/plain")
		} else {
			w.Header().Set("Content-Type", "text/html")
		}
		_, _ = w.Write([]byte("<head><TITLE data-x>\n Tom &amp;\n Jerry </title>"))
	}))
	defer srv.Close()

	open := newFetcher(func(netip.Addr) bool { return true })
	for path, want := range map[string]string{"/": "Tom & Jerry", "/text": ""} {
		if got, err := open.Fetch(t.Context(), srv.URL+path); err != nil || got != want {
			t.Errorf("%s: %q, %v", path, got, err)
		}
	}
	if _, err := NewFetcher().Fetch(t.Context(), srv.URL); !errors.Is(err, errNotPublic) {
		t.Errorf("loopback was not refused: %v", err)
	}
}

func TestPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"1.1.1.1": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.96.0.1": false, "192.168.1.5": false, "169.254.169.254": false,
		"100.100.100.100": false, "0.0.0.0": false, "::1": false, "fd7a:115c:a1e0::1": false, "64:ff9b::a00:1": false,
	} {
		if got := public(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}
