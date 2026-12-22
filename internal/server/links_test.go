package server

import (
	"strings"
	"testing"
)

func TestParseLink(t *testing.T) {
	for text, want := range map[string]string{
		"https://example.com/a":     "https://example.com/a",
		"HTTP://example.com":        "HTTP://example.com",
		"http://localhost:8080":     "http://localhost:8080",
		" www.reddit.com\n":         "https://www.reddit.com",
		"reddit.com":                "https://reddit.com",
		"Reddit.com/r/golang?x=1#a": "https://Reddit.com/r/golang?x=1#a",
		"stash.lab.bretting.se":     "https://stash.lab.bretting.se",
		"example.co.uk:8443/x":      "https://example.co.uk:8443/x",
		"medium.com/@someone":       "https://medium.com/@someone",
		"someone.github.io":         "https://someone.github.io",
		"räksmörgås.se":             "https://räksmörgås.se",
		"www.deno.sh":               "https://www.deno.sh",
		"install.sh/x":              "https://install.sh/x",
	} {
		if got, ok := parseLink(text); !ok || got != want {
			t.Errorf("%q: %q, %v", text, got, ok)
		}
	}
	for _, text := range []string{
		"", "hello", "two words.com", "notes.txt", "README.md", "install.sh", "main.go", "main.rs", "backup.zip",
		"3.14", "v0.3.0", "192.168.1.5", "co.uk", "anton@example.com", "a..com", ".com", "example.com.",
		"javascript:alert(1)", "mailto:a@example.com", "/etc/fstab", "https://", "ftp://example.com", "node.js/x",
	} {
		if got, ok := parseLink(text); ok {
			t.Errorf("%q became %q", text, got)
		}
	}
}

func TestSegments(t *testing.T) {
	for text, want := range map[string]string{
		"see https://example.com/a.":        "see [https://example.com/a]https://example.com/a|.",
		"(www.example.com), ok":             "([https://www.example.com]www.example.com|), ok",
		"reddit.com/r/a, or not":            "[https://reddit.com/r/a]reddit.com/r/a|, or not",
		"on example.com. Then":              "on [https://example.com]example.com|. Then",
		"https://a.com/b.com?u=c.com":       "[https://a.com/b.com?u=c.com]https://a.com/b.com?u=c.com|",
		"mail anton@example.com now":        "mail anton@example.com now",
		"first.last.se@example.com":         "first.last.se@example.com",
		"see README.md and v1.2.3, 3.14":    "see README.md and v1.2.3, 3.14",
		"~/src/example.com/x ./example.com": "~/src/example.com/x ./example.com",
		"nothing":                           "nothing",
	} {
		var got strings.Builder
		for _, s := range segments(text) {
			if s.Link != "" {
				got.WriteString("[" + s.Link + "]" + s.Text + "|")
			} else {
				got.WriteString(s.Text)
			}
		}
		if got.String() != want {
			t.Errorf("%q:\n got %s\nwant %s", text, got.String(), want)
		}
	}
}
