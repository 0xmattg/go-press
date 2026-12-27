// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package i18n

import (
	"context"
	"net/http"
	"regexp"
	"strings"
)

// A language prefix is the first path segment of a page in a language other
// than the site's default, such as /zh in /zh/cart. The request carries what
// was found there: core records it before it chooses a route.
type urlLanguageKey struct{}

type urlLanguage struct {
	code          string // "" when the URL has no language prefix
	path, rawPath string // the URL as the visitor asked for it
}

// SplitURLLanguage splits a path into its first segment and the rest, which
// always starts with a slash: "/zh/cart" gives "zh" and "/cart", "/zh" gives
// "zh" and "/". It does not know whether the segment is a language.
func SplitURLLanguage(path string) (code, rest string) {
	trimmed, ok := strings.CutPrefix(path, "/")
	if !ok {
		return "", path
	}
	code, rest, _ = strings.Cut(trimmed, "/")
	return code, "/" + rest
}

var languageCode = regexp.MustCompile(`^[A-Za-z]{2,3}([-_][A-Za-z0-9]{2,8})*$`)

// LooksLikeLanguageCode reports whether a path segment has the form of a
// language code. It says nothing about the languages a site uses.
func LooksLikeLanguageCode(segment string) bool { return languageCode.MatchString(segment) }

// WithURLLanguage records the language prefix of a request and returns the
// request without it: for "zh", /zh/cart becomes /cart. An empty code records
// that the URL has no prefix. The caller's request keeps its URL.
func WithURLLanguage(r *http.Request, code string) *http.Request {
	r = r.WithContext(context.WithValue(r.Context(), urlLanguageKey{}, urlLanguage{
		code: code, path: r.URL.Path, rawPath: r.URL.RawPath,
	}))
	if code != "" {
		u := *r.URL
		r.URL = &u
		UseRoutedPath(r)
	}
	return r
}

// URLLanguage returns the language prefix recorded for the request, or "" for
// none. It reports false when nothing has looked for a prefix yet.
func URLLanguage(r *http.Request) (code string, known bool) {
	if r == nil {
		return "", false
	}
	found, known := r.Context().Value(urlLanguageKey{}).(urlLanguage)
	return found.code, known
}

// URLLanguagePrefix returns the recorded prefix as it appears in the URL, such
// as "/zh", or "".
func URLLanguagePrefix(r *http.Request) string {
	if code, _ := URLLanguage(r); code != "" {
		return "/" + code
	}
	return ""
}

// UseRequestedPath puts the path the visitor asked for back on the request,
// and UseRoutedPath the one without the language prefix. Both leave requests
// without a recorded prefix alone.
func UseRequestedPath(r *http.Request) {
	if found, _ := r.Context().Value(urlLanguageKey{}).(urlLanguage); found.code != "" {
		r.URL.Path, r.URL.RawPath = found.path, found.rawPath
	}
}

// UseRoutedPath is described at UseRequestedPath.
func UseRoutedPath(r *http.Request) {
	found, _ := r.Context().Value(urlLanguageKey{}).(urlLanguage)
	if found.code == "" {
		return
	}
	_, r.URL.Path = SplitURLLanguage(found.path)
	r.URL.RawPath = ""
	if found.rawPath != "" {
		_, r.URL.RawPath = SplitURLLanguage(found.rawPath)
	}
}
