package link

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestFetch(t *testing.T) {
	const page = "<head><TITLE data-x>\n Tom &amp;\n Jerry </title>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		switch r.URL.Path {
		case "/page":
			h.Set("Content-Type", "text/html; charset=utf-8")
		case "/text":
			h.Set("Content-Type", "text/plain")
		case "/clip.mp4", "/clip":
			h.Set("Content-Type", "video/mp4")
		case "/named":
			h.Set("Content-Type", "image/gif")
			h.Set("Content-Disposition", `inline; filename="../cat.gif"`)
		case "/", "/big":
			h.Set("Content-Type", "image/svg+xml")
		case "/stream": // too big, without saying so up front
			h.Set("Content-Type", "video/mp4")
			w.(http.Flusher).Flush()
		case "/moved":
			http.Redirect(w, r, "/clip.mp4?sig=1", http.StatusFound)
			return
		default:
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/big" || r.URL.Path == "/stream" {
			_, _ = io.WriteString(w, strings.Repeat("x", 101))
			return
		}
		_, _ = io.WriteString(w, page)
	}))
	defer srv.Close()

	f := newFetcher(100, func(netip.Addr) bool { return true })
	for path, want := range map[string]struct {
		title, name, typ string
		fails            bool
	}{
		"/page":     {title: "Tom & Jerry"},
		"/text":     {},
		"/clip.mp4": {name: "clip.mp4", typ: "video/mp4"},
		"/clip":     {name: "clip.mp4", typ: "video/mp4"},
		"/moved":    {name: "clip.mp4", typ: "video/mp4"},
		"/named":    {name: "cat.gif", typ: "image/gif"},
		"/":         {name: "image.svg", typ: "image/svg+xml"},
		"/big":      {fails: true},
		"/stream":   {name: "stream.mp4", typ: "video/mp4", fails: true},
		"/missing":  {fails: true},
	} {
		var name, typ string
		title, err := f.Fetch(t.Context(), srv.URL+path, func(n, ty string, r io.Reader) error {
			name, typ = n, ty
			_, err := io.Copy(io.Discard, r)
			return err
		})
		if title != want.title || name != want.name || typ != want.typ || (err != nil) != want.fails {
			t.Errorf("%s: %q, %q, %q, %v", path, title, name, typ, err)
		}
	}

	if _, err := NewFetcher(100).Fetch(t.Context(), srv.URL, nil); !errors.Is(err, errNotPublic) {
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
