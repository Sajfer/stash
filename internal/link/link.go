// Package link looks at what a saved link points to: the title of a web page,
// or a picture or video to keep a copy of.
package link

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	maxPage  = 1 << 20
	maxRunes = 300
	// For the answer to arrive, and for all of a web page
	pageTimeout  = 10 * time.Second
	mediaTimeout = 5 * time.Minute
)

var titleTag = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

var errNotPublic = errors.New("address is not public")

// Not public, but not covered by netip's own checks
var otherPrivate = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier NAT, and Tailscale
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64
}

// Fetcher looks at links, on public addresses only: a pasted link must
// not make the server send requests into the cluster, LAN or tailnet.
type Fetcher struct {
	client   *http.Client
	maxMedia int64
}

// NewFetcher returns a Fetcher that saves media of up to maxMedia bytes.
func NewFetcher(maxMedia int64) *Fetcher { return newFetcher(maxMedia, public) }

func newFetcher(maxMedia int64, allowed func(netip.Addr) bool) *Fetcher {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		// Runs on the resolved address of every connection, so redirects and
		// DNS names pointing inside are covered too
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if !allowed(ap.Addr().Unmap()) {
				return errNotPublic
			}
			return nil
		},
	}
	return &Fetcher{maxMedia: maxMedia, client: &http.Client{
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: 5 * time.Second,
			ForceAttemptHTTP2:   true,
			DisableKeepAlives:   true,
		},
	}}
}

func public(a netip.Addr) bool {
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range otherPrivate {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// SaveFunc stores a picture or video.
type SaveFunc func(filename, typ string, r io.Reader) error

// Fetch requests the link once. A picture or video goes to save; for a web
// page the title is returned, or "" when it has none.
func (f *Fetcher) Fetch(ctx context.Context, url string, save SaveFunc) (title string, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timeout := time.AfterFunc(pageTimeout, cancel)
	defer timeout.Stop()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; stash)")
	// Not text/html: some sites then wrap their pictures in a page
	req.Header.Set("Accept", "*/*")
	resp, err := f.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status %s", resp.Status)
	}

	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case strings.HasPrefix(typ, "image/"), strings.HasPrefix(typ, "video/"):
		if resp.ContentLength > f.maxMedia {
			return "", fmt.Errorf("%s of %d MB is over the limit", typ, resp.ContentLength>>20)
		}
		timeout.Reset(mediaTimeout)
		// The size is not always announced, so it is also checked on the way
		return "", save(filename(resp, typ), typ, http.MaxBytesReader(nil, resp.Body, f.maxMedia))
	case typ == "text/html", typ == "application/xhtml+xml":
		return pageTitle(resp.Body)
	}
	return "", nil
}

// filename is the name the site gives, or the last part of the address.
func filename(resp *http.Response, typ string) string {
	_, params, _ := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	name := params["filename"]
	if name == "" {
		name = resp.Request.URL.Path
	}
	name = path.Base(name)
	if name == "." || name == "/" {
		name, _, _ = strings.Cut(typ, "/")
	}
	if path.Ext(name) == "" {
		_, ext, _ := strings.Cut(typ, "/")
		ext, _, _ = strings.Cut(ext, "+") // svg+xml
		name += "." + ext
	}
	return name
}

func pageTitle(r io.Reader) (string, error) {
	page, err := io.ReadAll(io.LimitReader(r, maxPage))
	if err != nil {
		return "", err
	}
	m := titleTag.FindSubmatch(page)
	if m == nil {
		return "", nil
	}
	text := html.UnescapeString(strings.ToValidUTF8(string(m[1]), "�"))
	runes := []rune(strings.Join(strings.Fields(text), " "))
	if len(runes) > maxRunes {
		runes = append(runes[:maxRunes-1], '…')
	}
	return string(runes), nil
}
