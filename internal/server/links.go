package server

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"
)

// Top-level domains that are more often the end of a file name. Without www.
// or a path, readme.md is a file and not a site in Moldova.
var fileEndings = []string{
	"cc", "md", "mov", "pl", "ps", "py", "rs", "sh", "so", "zip",
}

var bareHost = regexp.MustCompile(`^[\pL\pN]([\pL\pN.-]*[\pL\pN])?(:[0-9]+)?$`)

// parseLink returns the address when text is a link and nothing else. The
// scheme may be missing, like in www.example.com or example.com/page.
func parseLink(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text, " \t\r\n") {
		return "", false
	}
	if u, err := url.Parse(text); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		return text, u.Host != ""
	}

	host, rest := text, ""
	if i := strings.IndexAny(text, "/?#"); i >= 0 {
		host, rest = text[:i], text[i:]
	}
	if !bareHost.MatchString(host) {
		return "", false
	}
	link := "https://" + text
	u, err := url.Parse(link)
	if err != nil {
		return "", false
	}
	name := strings.ToLower(u.Hostname())
	suffix, official := publicsuffix.PublicSuffix(name)
	// Suffixes with a dot, like github.io, are on the list but not official
	if name == suffix || strings.Contains(name, "..") || !official && !strings.Contains(suffix, ".") {
		return "", false
	}
	if rest == "" && !strings.HasPrefix(name, "www.") && slices.Contains(fileEndings, suffix) {
		return "", false
	}
	return link, true
}

// Anything in a text that could be a link; parseLink decides about those
// without a scheme.
var linkInText = regexp.MustCompile(
	`(?i:https?://)[^\s<>"]*[^\s<>".,;:!?)\]']|[\pL\pN][\pL\pN-]*(?:\.[\pL\pN-]+)+(?::[0-9]+)?(?:[/?#](?:[^\s<>"]*[^\s<>".,;:!?)\]'])?)?`)

// segment is a piece of text, and a link when Link is set.
type segment struct{ Text, Link string }

func segments(text string) []segment {
	var out []segment
	end := 0
	for _, m := range linkInText.FindAllStringIndex(text, -1) {
		link, ok := parseLink(text[m[0]:m[1]])
		// Part of something else, like an e-mail address or a file path
		before, _ := utf8.DecodeLastRuneInString(text[:m[0]])
		after, _ := utf8.DecodeRuneInString(text[m[1]:])
		if !ok || strings.ContainsRune(`@/\.-_=~`, before) || after == '@' || after == '_' {
			continue
		}
		out = append(out, segment{Text: text[end:m[0]]}, segment{text[m[0]:m[1]], link})
		end = m[1]
	}
	return append(out, segment{Text: text[end:]})
}
