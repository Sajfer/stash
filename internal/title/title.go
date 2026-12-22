// Package title looks up the title of a saved web page.
package title

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	maxPage  = 1 << 20
	maxRunes = 300
)

var titleTag = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

var errNotPublic = errors.New("address is not public")

// Not public, but not covered by netip's own checks
var otherPrivate = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier NAT, and Tailscale
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64
}

// Fetcher fetches page titles, from public addresses only: a pasted link must
// not make the server send requests into the cluster, LAN or tailnet.
type Fetcher struct{ client *http.Client }

// NewFetcher returns a ready Fetcher.
func NewFetcher() *Fetcher { return newFetcher(public) }

func newFetcher(allowed func(netip.Addr) bool) *Fetcher {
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
	return &Fetcher{client: &http.Client{
		Timeout: 10 * time.Second,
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

// Fetch returns the page's title, or "" when it has none.
func (f *Fetcher) Fetch(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; stash)")
	req.Header.Set("Accept", "text/html")
	resp, err := f.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status %s", resp.Status)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "html") {
		return "", nil
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, maxPage))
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
