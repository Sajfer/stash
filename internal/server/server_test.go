package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sajfer/stash/internal/link"
	"github.com/sajfer/stash/internal/store"
)

type fixture struct {
	t   *testing.T
	app *Server
	dir string
}

func setup(t *testing.T, opts Options) fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if opts.MaxUpload == 0 {
		opts.MaxUpload = 1 << 20
	}
	app := New(st, opts)
	t.Cleanup(func() { app.Wait(); _ = st.Close() })
	return fixture{t, app, dir}
}

func (f fixture) do(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f.app.ServeHTTP(rec, req)
	return rec
}

func (f fixture) call(method, path string) *httptest.ResponseRecorder {
	return f.do(httptest.NewRequest(method, path, nil))
}

type upload struct{ name, typ, body string }

func form(path string, fields map[string]string, files ...upload) *http.Request {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	for _, file := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", multipart.FileContentDisposition("file", file.name))
		h.Set("Content-Type", file.typ)
		w, _ := mw.CreatePart(h)
		_, _ = io.WriteString(w, file.body)
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func (f fixture) save(fields map[string]string, files ...upload) []store.Item {
	f.t.Helper()
	rec := f.do(form("/api/items", fields, files...))
	if rec.Code != http.StatusCreated {
		f.t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	return decode(f.t, rec)
}

func (f fixture) list(query string) []store.Item {
	f.t.Helper()
	return decode(f.t, f.call(http.MethodGet, "/api/items"+query))
}

func (f fixture) blobs() int {
	files, err := os.ReadDir(filepath.Join(f.dir, "blobs"))
	if err != nil {
		f.t.Fatal(err)
	}
	return len(files)
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) []store.Item {
	t.Helper()
	var items []store.Item
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("%v in %q", err, rec.Body)
	}
	return items
}

func TestTextAndLinks(t *testing.T) {
	for _, tc := range []struct {
		name           string
		fields         map[string]string
		kind, text, ti string
	}{
		{"text", map[string]string{"text": "  indented\n"}, "text", "  indented\n", ""},
		{"link", map[string]string{"text": " https://example.com/a \n"}, "link", "https://example.com/a", ""},
		{"text with link", map[string]string{"text": "see https://example.com"}, "text", "see https://example.com", ""},
		{"script url", map[string]string{"text": "javascript:alert(1)"}, "text", "javascript:alert(1)", ""},
		{"shared url", map[string]string{"url": "https://example.com", "title": "Ex"}, "link", "https://example.com", "Ex"},
		{"shared twice", map[string]string{"url": "https://example.com", "text": "https://example.com"}, "link", "https://example.com", ""},
		{"shared text and url", map[string]string{"url": "https://example.com", "text": "Look"}, "text", "Look\nhttps://example.com", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := setup(t, Options{}).save(tc.fields)[0]
			if it.Kind != tc.kind || it.Text != tc.text || it.Title != tc.ti {
				t.Errorf("got %+v", it)
			}
		})
	}
}

func TestURLEncodedForm(t *testing.T) {
	f := setup(t, Options{})
	req := httptest.NewRequest(http.MethodPost, "/api/items", strings.NewReader("text=hi+there"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := f.do(req); rec.Code != http.StatusCreated || decode(t, rec)[0].Text != "hi there" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestFiles(t *testing.T) {
	f := setup(t, Options{})
	items := f.save(map[string]string{"text": "caption"},
		upload{"blåbär.png", "image/png", "pixels"},
		upload{"evil.html", "text/html", "<script>"},
		upload{"evil.svg", "image/svg+xml", "<svg/>"})
	if len(items) != 4 {
		t.Fatalf("got %d items", len(items))
	}
	for i, want := range []struct{ kind, disposition string }{
		{"image", "inline"}, {"file", "attachment"}, {"image", "attachment"},
	} {
		rec := f.call(http.MethodGet, "/files/"+items[i].ID)
		if items[i].Kind != want.kind || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), want.disposition) {
			t.Errorf("%s: kind %s, %v", items[i].Filename, items[i].Kind, rec.Header())
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s is not sandboxed", items[i].Filename)
		}
	}
	if items[0].Filename != "blåbär.png" || items[0].Size != 6 {
		t.Errorf("got %+v", items[0])
	}
	rec := f.call(http.MethodGet, "/files/"+items[0].ID+"?download")
	if rec.Body.String() != "pixels" || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("%v %q", rec.Header(), rec.Body)
	}
}

func TestFailedUploadLeavesNothing(t *testing.T) {
	f := setup(t, Options{MaxUpload: 2000})
	big := form("/api/items", nil, upload{"a", "text/plain", "ok"}, upload{"b", "text/plain", strings.Repeat("x", 5000)})
	if rec := f.do(big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("too big: %d %s", rec.Code, rec.Body)
	}

	// Cut off right after the first file, before the closing boundary
	whole := form("/api/items", nil, upload{"a", "text/plain", "ok"})
	body, _ := io.ReadAll(whole.Body)
	cut := httptest.NewRequest(http.MethodPost, "/api/items", bytes.NewReader(body[:len(body)-4]))
	cut.Header = whole.Header
	if rec := f.do(cut); rec.Code != http.StatusBadRequest {
		t.Errorf("cut off: %d %s", rec.Code, rec.Body)
	}

	if rec := f.do(form("/api/items", map[string]string{"text": " "})); rec.Code != http.StatusBadRequest {
		t.Errorf("empty: %d", rec.Code)
	}
	if n := len(f.list("")); n != 0 || f.blobs() != 0 {
		t.Errorf("%d items and %d files left", n, f.blobs())
	}
}

func TestListPinAndDelete(t *testing.T) {
	f := setup(t, Options{})
	old := f.save(map[string]string{"text": "100% old"})[0]
	pic := f.save(nil, upload{"cat.png", "image/png", "x"})[0]
	f.save(map[string]string{"text": "new"})

	if rec := f.call(http.MethodPut, "/api/items/"+old.ID+"/pin"); rec.Code != http.StatusNoContent {
		t.Fatalf("pin: %d", rec.Code)
	}
	if got := f.list(""); len(got) != 3 || got[0].ID != old.ID || !got[0].Pinned || got[1].Text != "new" {
		t.Errorf("got %+v", got)
	}
	for query, want := range map[string]int{"?q=CAT": 1, "?q=0%25": 1, "?q=%25": 1, "?q=_": 0, "?kind=text": 2, "?limit=1": 1} {
		if got := len(f.list(query)); got != want {
			t.Errorf("%s: got %d, want %d", query, got, want)
		}
	}

	if rec := f.call(http.MethodDelete, "/api/items/"+pic.ID); rec.Code != http.StatusNoContent || f.blobs() != 0 {
		t.Errorf("delete: %d, %d files left", rec.Code, f.blobs())
	}
	for _, path := range []string{"/files/" + pic.ID, "/files/" + old.ID, "/files/..%2Fstash.db"} {
		if rec := f.call(http.MethodGet, path); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

func TestOtherSitesCannotWrite(t *testing.T) {
	f := setup(t, Options{})
	for site, want := range map[string]int{
		"cross-site": http.StatusForbidden, "same-origin": http.StatusSeeOther, "none": http.StatusSeeOther,
	} {
		req := form("/share", map[string]string{"text": "x"})
		req.Header.Set("Sec-Fetch-Site", site)
		if rec := f.do(req); rec.Code != want {
			t.Errorf("%s: %d, want %d", site, rec.Code, want)
		}
	}
}

func TestTitleAndEvents(t *testing.T) {
	release := make(chan struct{})
	f := setup(t, Options{FetchLink: func(context.Context, string, link.SaveFunc) (string, error) {
		<-release
		return "Example", nil
	}})
	srv := httptest.NewServer(f.app)
	defer srv.Close()
	defer f.app.Stop()

	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make(chan string, 10)
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := resp.Body.Read(buf)
			if err != nil {
				close(got)
				return
			}
			got <- string(buf[:n])
		}
	}()
	expect := func(want string) {
		t.Helper()
		select {
		case msg := <-got:
			if !strings.Contains(msg, want) {
				t.Fatalf("got %q, want %q", msg, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %q", want)
		}
	}
	expect("hello")
	f.save(map[string]string{"text": "https://example.com"})
	expect("changed")
	close(release)
	expect("changed")
	if title := f.list("")[0].Title; title != "Example" {
		t.Errorf("title %q", title)
	}
}

func TestLinkToMedia(t *testing.T) {
	var broken, deleted bool
	var f fixture
	f = setup(t, Options{FetchLink: func(_ context.Context, _ string, save link.SaveFunc) (string, error) {
		if deleted {
			f.call(http.MethodDelete, "/api/items/"+f.list("?q=gone")[0].ID)
		}
		r := io.Reader(strings.NewReader("moving"))
		if broken {
			r = io.MultiReader(r, iotest.ErrReader(io.ErrUnexpectedEOF))
		}
		return "", save("cat.gif", "image/gif", r)
	}})
	it := f.save(map[string]string{"text": "https://example.com/cat"})[0]
	f.app.Wait()
	got := f.list("?kind=image")
	if len(got) != 1 || got[0].Kind != "link" || got[0].Filename != "cat.gif" || got[0].Size != 6 || got[0].Text != it.Text {
		t.Fatalf("got %+v", got)
	}
	if body := f.call(http.MethodGet, "/files/"+it.ID).Body.String(); body != "moving" {
		t.Errorf("file: %q", body)
	}
	if body := f.call(http.MethodGet, "/").Body.String(); !strings.Contains(body, `<img src="/files/`+it.ID) || !strings.Contains(body, it.Text) {
		t.Error("the page lacks the picture or the link")
	}
	f.call(http.MethodDelete, "/api/items/"+it.ID)

	broken = true
	it = f.save(map[string]string{"text": "https://example.com/broken"})[0]
	f.app.Wait()
	if got := f.list(""); len(got) != 1 || got[0].Mime != "" || f.blobs() != 0 {
		t.Errorf("after a failed download: %+v, %d files", got, f.blobs())
	}
	if rec := f.call(http.MethodGet, "/files/"+it.ID); rec.Code != http.StatusNotFound {
		t.Errorf("file of a plain link: %d", rec.Code)
	}

	broken, deleted = false, true
	f.save(map[string]string{"text": "https://example.com/gone"})
	f.app.Wait()
	if len(f.list("")) != 1 || f.blobs() != 0 {
		t.Errorf("deleted while downloading: %d files", f.blobs())
	}
}

func TestUI(t *testing.T) {
	f := setup(t, Options{})
	if rec := f.call(http.MethodGet, "/"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>Stash") {
		t.Errorf("index: %d", rec.Code)
	}
	if typ := f.call(http.MethodGet, "/manifest.webmanifest").Header().Get("Content-Type"); typ != "application/manifest+json" {
		t.Errorf("manifest: %s", typ)
	}
	if rec := f.call(http.MethodGet, "/healthz"); rec.Code != http.StatusOK {
		t.Errorf("healthz: %d", rec.Code)
	}
}
