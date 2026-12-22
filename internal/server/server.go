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

	"github.com/sajfer/stash/internal/store"
	"github.com/sajfer/stash/web"
)

const (
	maxText      = 1 << 20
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
	// FetchTitle looks up a link's title; nil turns that off
	FetchTitle func(ctx context.Context, url string) (string, error)
}

// Server handles every request.
type Server struct {
	store   *store.Store
	opts    Options
	events  *events
	handler http.Handler
	jobs    sync.WaitGroup
}

// New returns a Server for st.
func New(st *store.Store, opts Options) *Server {
	s := &Server{store: st, opts: opts, events: newEvents()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/items", s.list)
	mux.HandleFunc("POST /api/items", s.create)
	mux.HandleFunc("DELETE /api/items/{id}", s.remove)
	mux.HandleFunc("PUT /api/items/{id}/pin", s.pin(true))
	mux.HandleFunc("DELETE /api/items/{id}/pin", s.pin(false))
	mux.HandleFunc("GET /api/events", s.events.serve)
	mux.HandleFunc("GET /files/{id}", s.file)
	mux.HandleFunc("POST /share", s.share)
	mux.HandleFunc("GET /healthz", s.health)
	mux.Handle("GET /", ui())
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

// CloseStreams ends the open event streams.
func (s *Server) CloseStreams() { s.events.close() }

// Wait waits for background work.
func (s *Server) Wait() { s.jobs.Wait() }

func ui() http.Handler {
	files := http.FileServerFS(web.Files())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' blob:; object-src 'none'; "+
				"base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		// Embedded files have no modification time; always load the current UI
		w.Header().Set("Cache-Control", "no-cache")
		if r.URL.Path == "/manifest.webmanifest" {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		files.ServeHTTP(w, r)
	})
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := defaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			http.Error(w, "limit must be a positive number", http.StatusBadRequest)
			return
		}
		limit = min(n, maxLimit)
	}
	items, err := s.store.List(r.Context(), store.Query{
		Kind: q.Get("kind"), Search: q.Get("q"), Limit: limit,
	})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	items, err := s.save(w, r)
	if err != nil {
		fail(w, err)
		return
	}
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
// url and title. Either all of it is saved or nothing.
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
		for _, name := range []string{"text", "url", "title"} {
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
		if kind == store.KindLink && title == "" {
			s.lookUpTitle(it)
		}
	}
	if len(items) == 0 {
		return items, badRequest("nothing to save")
	}
	return items, nil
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

func (s *Server) lookUpTitle(it store.Item) {
	if s.opts.FetchTitle == nil {
		return
	}
	s.jobs.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		title, err := s.opts.FetchTitle(ctx, it.Text)
		if err != nil {
			slog.Info("no title for link", "id", it.ID, "error", err)
			return
		}
		if title == "" {
			return
		}
		if err := s.store.SetTitle(ctx, it.ID, title); err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				slog.Error("could not save title", "id", it.ID, "error", err)
			}
			return
		}
		s.events.publish()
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

func (s *Server) changed(w http.ResponseWriter, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	s.events.publish()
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
