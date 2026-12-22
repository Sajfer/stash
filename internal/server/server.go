// Package server is Stash's HTTP API and web UI.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sajfer/stash/internal/link"
	"github.com/sajfer/stash/internal/store"
)

const (
	maxText      = 1 << 20
	maxTags      = 20
	maxTagRunes  = 50
	defaultLimit = 60
	maxLimit     = 5000
)

// Types browsers may show directly. Everything else is a download, so a saved
// HTML or SVG file never runs as part of this site.
var inlineTypes = []string{
	"image/png", "image/jpeg", "image/gif", "image/webp", "image/avif",
	"image/heic", "image/heif", "text/plain",
}

// Options configure a Server.
type Options struct {
	// MaxUpload is the largest request in bytes
	MaxUpload int64
	// FetchLink looks at a saved link, see link.Fetcher; nil turns that off
	FetchLink func(ctx context.Context, url string, save link.SaveFunc) (title string, err error)
}

// Server handles every request.
type Server struct {
	store   *store.Store
	opts    Options
	events  *events
	handler http.Handler
	// Background work, and what stops it
	jobs   sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
}

// New returns a Server for st.
func New(st *store.Store, opts Options) *Server {
	s := &Server{store: st, opts: opts, events: newEvents()}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/items", s.list)
	mux.HandleFunc("POST /api/items", s.create)
	mux.HandleFunc("DELETE /api/items/{id}", s.remove)
	mux.HandleFunc("PUT /api/items/{id}/pin", s.pin(true))
	mux.HandleFunc("DELETE /api/items/{id}/pin", s.pin(false))
	mux.HandleFunc("POST /api/items/{id}/tags", s.addTags)
	mux.HandleFunc("DELETE /api/items/{id}/tags", s.removeTag)
	mux.HandleFunc("GET /api/tags", s.tags)
	mux.HandleFunc("GET /api/events", s.events.serve)
	mux.HandleFunc("GET /files/{id}", s.file)
	mux.HandleFunc("POST /share", s.share)
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /{$}", s.page)
	mux.Handle("GET /", static())
	// There is no login, so other websites must not be able to use a
	// visitor's browser to write here
	s.handler = http.NewCrossOriginProtection().Handler(mux)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.handler.ServeHTTP(w, r)
}

// Stop ends the open event streams and background work.
func (s *Server) Stop() {
	s.events.close()
	s.cancel()
}

// Wait waits for background work.
func (s *Server) Wait() { s.jobs.Wait() }

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		fail(w, err)
		return
	}
	items, err := s.store.List(r.Context(), q)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func parseQuery(r *http.Request) (store.Query, error) {
	v := r.URL.Query()
	q := store.Query{
		Kind: v.Get("kind"), Tag: v.Get("tag"),
		Search: strings.TrimSpace(v.Get("q")), Limit: defaultLimit,
	}
	if l := v.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 {
			return q, badRequest("limit must be a positive number")
		}
		q.Limit = min(n, maxLimit)
	}
	return q, nil
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	items, err := s.save(w, r)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("HX-Trigger", changedEvent)
	writeJSON(w, http.StatusCreated, items)
}

// share receives the phone's share sheet (share_target in the manifest).
func (s *Server) share(w http.ResponseWriter, r *http.Request) {
	if _, err := s.save(w, r); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// badRequest is an error the client can fix.
type badRequest string

func (e badRequest) Error() string { return string(e) }

// save stores everything in a form: any number of files, and the fields text,
// url, title and tags. The tags go on everything in the form. Either all of it is saved or nothing.
func (s *Server) save(w http.ResponseWriter, r *http.Request) (items []store.Item, err error) {
	r.Body = http.MaxBytesReader(w, r.Body, s.opts.MaxUpload)
	ctx := r.Context()
	defer func() {
		if err == nil {
			s.events.publish()
			return
		}
		for _, it := range items {
			if derr := s.store.Delete(context.WithoutCancel(ctx), it.ID); derr != nil {
				slog.Error("could not undo a failed upload", "id", it.ID, "error", derr)
			}
		}
	}()

	fields := map[string]string{}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch mediaType {
	case "application/x-www-form-urlencoded":
		if err := r.ParseForm(); err != nil {
			return items, clientError(err)
		}
		for _, name := range []string{"text", "url", "title", "tags"} {
			fields[name] = r.PostForm.Get(name)
		}
	case "multipart/form-data":
		// Read part by part: files go straight to disk
		mr, err := r.MultipartReader()
		if err != nil {
			return items, clientError(err)
		}
		for {
			part, err := mr.NextPart()
			// Not errors.Is: a form that was cut off wraps io.EOF
			if err == io.EOF {
				break
			}
			if err != nil {
				return items, clientError(err)
			}
			if part.FileName() == "" {
				value, err := io.ReadAll(io.LimitReader(part, maxText+1))
				if err != nil {
					return items, clientError(err)
				}
				fields[part.FormName()] = string(value)
				continue
			}
			name := part.FileName()
			typ := fileType(name, part.Header.Get("Content-Type"))
			kind := store.KindFile
			if strings.HasPrefix(typ, "image/") {
				kind = store.KindImage
			}
			it, err := s.store.AddFile(ctx, kind, name, typ, part)
			if err != nil {
				return items, clientError(err)
			}
			items = append(items, it)
		}
	default:
		return items, badRequest("send a form with the fields text or file")
	}

	tags, err := parseTags(fields["tags"])
	if err != nil {
		return items, err
	}
	text, title := combine(fields)
	if len(text) > maxText {
		return items, badRequest("the text is too long; save it as a file instead")
	}
	if strings.TrimSpace(text) != "" {
		kind := store.KindText
		if isLink(text) {
			kind, text = store.KindLink, strings.TrimSpace(text)
		}
		it, err := s.store.AddText(ctx, kind, text, title)
		if err != nil {
			return items, err
		}
		items = append(items, it)
	}
	if len(items) == 0 {
		return items, badRequest("nothing to save")
	}
	if len(tags) > 0 {
		for i := range items {
			if err := s.store.AddTags(ctx, items[i].ID, tags); err != nil {
				return items, err
			}
			items[i].Tags = tags
		}
	}
	for _, it := range items {
		if it.Kind == store.KindLink {
			s.fetchLink(it)
		}
	}
	return items, nil
}

// parseTags reads a comma-separated list. Tags are lower case, so Recipes and
// recipes are the same one.
func parseTags(list string) ([]string, error) {
	tags := []string{}
	for tag := range strings.SplitSeq(list, ",") {
		tag = strings.TrimLeft(strings.TrimSpace(tag), "#")
		tag = strings.ToLower(strings.Join(strings.Fields(tag), " "))
		if tag == "" {
			continue
		}
		if utf8.RuneCountInString(tag) > maxTagRunes {
			return nil, badRequest(fmt.Sprintf("a tag can have at most %d characters", maxTagRunes))
		}
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	tags = slices.Compact(tags)
	if len(tags) > maxTags {
		return nil, badRequest(fmt.Sprintf("at most %d tags at a time", maxTags))
	}
	return tags, nil
}

// combine merges the form fields into one text. Apps disagree on where they
// put a shared link: most use text, some url, some both.
func combine(fields map[string]string) (text, title string) {
	text, title = fields["text"], strings.TrimSpace(fields["title"])
	link := strings.TrimSpace(fields["url"])
	switch {
	case link == "" || strings.Contains(text, link):
	case strings.TrimSpace(text) == "":
		text = link
	default:
		text += "\n" + link
	}
	return text, title
}

func isLink(text string) bool {
	text = strings.TrimSpace(text)
	if strings.ContainsAny(text, " \t\r\n") {
		return false
	}
	u, err := url.Parse(text)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func fileType(name, declared string) string {
	typ, _, err := mime.ParseMediaType(declared)
	if err != nil || typ == "application/octet-stream" {
		typ, _, _ = mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(name)))
	}
	if typ == "" {
		return "application/octet-stream"
	}
	return typ
}

// fetchLink adds the page's title, or a copy of the picture or video, to a
// link in the background. When that fails it stays an ordinary link.
func (s *Server) fetchLink(it store.Item) {
	if s.opts.FetchLink == nil {
		return
	}
	s.jobs.Go(func() {
		saved := false
		title, err := s.opts.FetchLink(s.ctx, it.Text, func(filename, typ string, r io.Reader) error {
			err := s.store.AttachFile(s.ctx, it.ID, filename, typ, r)
			saved = err == nil
			return err
		})
		if err == nil && title != "" && it.Title == "" {
			err = s.store.SetTitle(s.ctx, it.ID, title)
			saved = err == nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			slog.Info("could not look at link", "id", it.ID, "error", err)
		}
		if saved {
			s.events.publish()
		}
	})
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	s.changed(w, s.store.Delete(r.Context(), r.PathValue("id")))
}

func (s *Server) pin(pinned bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.changed(w, s.store.SetPinned(r.Context(), r.PathValue("id"), pinned))
	}
}

func (s *Server) tags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.store.Tags(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tags)
}

func (s *Server) addTags(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxText)
	tags, err := parseTags(r.PostFormValue("tags"))
	if err == nil && len(tags) == 0 {
		err = badRequest("no tag given")
	}
	if err == nil {
		err = s.store.AddTags(r.Context(), r.PathValue("id"), tags)
	}
	s.changed(w, err)
}

func (s *Server) removeTag(w http.ResponseWriter, r *http.Request) {
	s.changed(w, s.store.RemoveTag(r.Context(), r.PathValue("id"), r.URL.Query().Get("tag")))
}

func (s *Server) changed(w http.ResponseWriter, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	s.events.publish()
	w.Header().Set("HX-Trigger", changedEvent)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) file(w http.ResponseWriter, r *http.Request) {
	it, f, err := s.store.OpenFile(r.Context(), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	defer f.Close()
	disposition := "attachment"
	if !r.URL.Query().Has("download") && showInline(it.Mime) {
		disposition = "inline"
	}
	typ := it.Mime
	if typ == "text/plain" {
		typ += "; charset=utf-8"
	}
	h := w.Header()
	h.Set("Content-Type", typ)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": it.Filename}))
	h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; sandbox")
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(w, r, "", time.UnixMilli(it.Created), f)
}

func showInline(typ string) bool {
	return slices.Contains(inlineTypes, typ) ||
		strings.HasPrefix(typ, "video/") || strings.HasPrefix(typ, "audio/")
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		fail(w, err)
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}

// clientError marks errors from reading the request, but keeps the ones fail
// has its own answer for.
func clientError(err error) error {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return err
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, http.ErrMissingBoundary) {
		return badRequest("the upload was cut off or is not a valid form")
	}
	return err
}

func fail(w http.ResponseWriter, err error) {
	var bad badRequest
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &bad):
		http.Error(w, bad.Error(), http.StatusBadRequest)
	case errors.As(err, &tooBig):
		http.Error(w, fmt.Sprintf("too large, the limit is %d MB", tooBig.Limit>>20), http.StatusRequestEntityTooLarge)
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, context.Canceled):
		// The client is gone
	default:
		slog.Error("request failed", "error", err)
		http.Error(w, "something went wrong, see the server log", http.StatusInternalServerError)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("could not send response", "error", err)
	}
}
