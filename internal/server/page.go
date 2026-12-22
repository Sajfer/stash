package server

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sajfer/stash/internal/store"
	"github.com/sajfer/stash/web"
)

// changedEvent makes the page reload its list, through htmx's HX-Trigger.
const changedEvent = "stash-changed"

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"size":     formatSize,
	"when":     func(ms int64) string { return formatTime(time.UnixMilli(ms), time.Now()) },
	"datetime": func(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) },
	"segments": segments,
	"shortURL": shortURL,
	"long":     func(s string) bool { return len(s) > 1200 || strings.Count(s, "\n") >= 12 },
	"isType":   func(typ, prefix string) bool { return strings.HasPrefix(typ, prefix+"/") },
}).ParseFS(web.Templates(), "*.html"))

type pageData struct {
	Query store.Query
	Items []store.Item
	Tags  []store.TagCount
	// Next is the limit that shows more, or 0 when everything is shown
	Next int
	// Update is set when htmx only replaces parts of the page
	Update bool
}

// Filtered reports whether some items may be hidden.
func (d pageData) Filtered() bool {
	return d.Query.Search != "" || d.Query.Kind != "" || d.Query.Tag != ""
}

// page serves the whole page, or only the list and tags when htmx asks.
func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		fail(w, err)
		return
	}
	data := pageData{Query: q, Update: r.Header.Get("HX-Request") == "true"}
	// One extra tells whether there is more
	more := q
	more.Limit++
	if data.Items, err = s.store.List(r.Context(), more); err != nil {
		fail(w, err)
		return
	}
	if len(data.Items) > q.Limit {
		data.Items = data.Items[:q.Limit]
		if q.Limit < maxLimit {
			data.Next = min(q.Limit+defaultLimit, maxLimit)
		}
	}
	if data.Tags, err = s.store.Tags(r.Context()); err != nil {
		fail(w, err)
		return
	}
	// Keep the chosen tag visible when its last item is gone
	if q.Tag != "" && !slices.ContainsFunc(data.Tags, func(t store.TagCount) bool { return t.Tag == q.Tag }) {
		data.Tags = append(data.Tags, store.TagCount{Tag: q.Tag})
	}

	name := "page.html"
	if data.Update {
		name = "update"
		// So a reload, or a bookmark, shows the same list
		w.Header().Set("HX-Replace-Url", pageURL(q))
	}
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		fail(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Vary", "HX-Request")
	h.Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' blob:; object-src 'none'; "+
			"base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	_, _ = buf.WriteTo(w)
}

func pageURL(q store.Query) string {
	v := url.Values{}
	for key, value := range map[string]string{"q": q.Search, "kind": q.Kind, "tag": q.Tag} {
		if value != "" {
			v.Set(key, value)
		}
	}
	if q.Limit != defaultLimit {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if len(v) == 0 {
		return "/"
	}
	return "/?" + v.Encode()
}

func static() http.Handler {
	files := http.FileServerFS(web.Static())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Embedded files have no modification time; always load the current ones
		w.Header().Set("Cache-Control", "no-cache")
		if r.URL.Path == "/manifest.webmanifest" {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		files.ServeHTTP(w, r)
	})
}

var linkInText = regexp.MustCompile(`https?://[^\s<>"]*[^\s<>".,;:!?)\]']`)

// segment is a piece of text, or a link when Link is set.
type segment struct {
	Text string
	Link bool
}

func segments(text string) []segment {
	var out []segment
	end := 0
	for _, m := range linkInText.FindAllStringIndex(text, -1) {
		out = append(out, segment{text[end:m[0]], false}, segment{text[m[0]:m[1]], true})
		end = m[1]
	}
	return append(out, segment{text[end:], false})
}

// formatTime leaves out the year when it is the current one.
func formatTime(t, now time.Time) string {
	if t.Year() == now.Year() {
		return t.Format("2 Jan, 15:04")
	}
	return t.Format("2 Jan 2006, 15:04")
}

// shortURL is the part of a link worth reading: no scheme, www or parameters.
func shortURL(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return link
	}
	return strings.TrimPrefix(u.Host, "www.") + strings.TrimSuffix(u.Path, "/")
}

func formatSize(bytes int64) string {
	size, unit := float64(bytes), "B"
	for _, next := range []string{"kB", "MB", "GB"} {
		if size < 1000 {
			break
		}
		size, unit = size/1000, next
	}
	if unit != "B" && size < 10 {
		return fmt.Sprintf("%.1f %s", size, unit)
	}
	return fmt.Sprintf("%.0f %s", size, unit)
}
