package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func (f fixture) addTags(id, tags string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/items/"+id+"/tags",
		strings.NewReader(url.Values{"tags": {tags}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return f.do(req).Code
}

func TestTags(t *testing.T) {
	f := setup(t, Options{})
	items := f.save(map[string]string{"text": "x", "tags": " #Recipes, åäö  & c/d,recipes,,"}, upload{"a.txt", "text/plain", "a"})
	want := []string{"recipes", "åäö & c/d"}
	for _, it := range append(items, f.list("")...) {
		if !slices.Equal(it.Tags, want) {
			t.Errorf("%s has %q", it.ID, it.Tags)
		}
	}

	id := items[0].ID
	if code := f.addTags(id, "New, recipes"); code != http.StatusNoContent {
		t.Errorf("add: %d", code)
	}
	for query, n := range map[string]int{"?tag=new": 1, "?tag=recipes": 2, "?tag=recip": 0, "?q=recip": 2, "?tag=recipes&kind=text": 1} {
		if got := len(f.list(query)); got != n {
			t.Errorf("%s: got %d, want %d", query, got, n)
		}
	}
	path := "/api/items/" + id + "/tags?tag=" + url.QueryEscape("åäö & c/d")
	if rec := f.call(http.MethodDelete, path); rec.Code != http.StatusNoContent {
		t.Errorf("remove: %d", rec.Code)
	}
	if got := f.list("?tag=new")[0].Tags; !slices.Equal(got, []string{"new", "recipes"}) {
		t.Errorf("got %q", got)
	}

	for _, tc := range []struct {
		id, tags string
		code     int
	}{{id, " , ", 400}, {id, strings.Repeat("x", 51), 400}, {"nope", "a", 404}} {
		if code := f.addTags(tc.id, tc.tags); code != tc.code {
			t.Errorf("%+v: got %d", tc, code)
		}
	}

	// Tags go away with their last item
	for _, it := range items {
		f.call(http.MethodDelete, "/api/items/"+it.ID)
	}
	if body := f.call(http.MethodGet, "/api/tags").Body.String(); body != "[]\n" {
		t.Errorf("left: %s", body)
	}
}

func TestBadTagsSaveNothing(t *testing.T) {
	f := setup(t, Options{})
	rec := f.do(form("/api/items", map[string]string{"tags": strings.Repeat("x", 51)}, upload{"a", "text/plain", "a"}))
	if rec.Code != http.StatusBadRequest || len(f.list("")) != 0 || f.blobs() != 0 {
		t.Errorf("%d, %d items", rec.Code, len(f.list("")))
	}
}

func TestPage(t *testing.T) {
	f := setup(t, Options{})
	f.save(map[string]string{"text": `<script>alert("1")</script> https://example.com/?a=1&b=2.`, "tags": `"><b>`})
	f.save(map[string]string{"text": "second"})

	body := f.call(http.MethodGet, "/").Body.String()
	for _, want := range []string{"<!doctype html>", "&lt;script&gt;", `href="https://example.com/?a=1&amp;b=2"`, "second"} {
		if !strings.Contains(body, want) {
			t.Errorf("page has no %s", want)
		}
	}
	for _, bad := range []string{"<script>alert", "<b>", "hx-swap-oob", "ZgotmplZ"} {
		if strings.Contains(body, bad) {
			t.Errorf("page has %s", bad)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/?q=&kind=&tag=&limit=1", nil)
	req.Header.Set("HX-Request", "true")
	rec := f.do(req)
	body = rec.Body.String()
	if strings.Contains(body, "<html") || !strings.Contains(body, "hx-swap-oob") || !strings.Contains(body, `{"limit": 61}`) {
		t.Errorf("update: %s", body)
	}
	if got := rec.Header().Get("HX-Replace-Url"); got != "/?limit=1" {
		t.Errorf("url %q", got)
	}
	if rec := f.call(http.MethodGet, "/?limit=x"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad limit: %d", rec.Code)
	}
}

func TestShortURL(t *testing.T) {
	for link, want := range map[string]string{
		"https://www.example.com/":            "example.com",
		"http://example.com:81/a%20b/c?x=1#y": "example.com:81/a b/c",
	} {
		if got := shortURL(link); got != want {
			t.Errorf("%s: %s", link, got)
		}
	}
}

func TestFormatTime(t *testing.T) {
	at := time.Date(2026, 12, 31, 23, 5, 0, 0, time.UTC)
	if got := formatTime(at, at); got != "31 Dec, 23:05" {
		t.Error(got)
	}
	if got := formatTime(at, at.Add(time.Hour)); got != "31 Dec 2026, 23:05" {
		t.Error(got)
	}
}

func TestFormatSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", 1400: "1.4 kB", 3e7: "30 MB", 5e12: "5000 GB"} {
		if got := formatSize(n); got != want {
			t.Errorf("%d: %s", n, got)
		}
	}
}
