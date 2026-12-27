// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package i18n

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSplitURLLanguage(t *testing.T) {
	for path, want := range map[string][2]string{
		"/zh/cart": {"zh", "/cart"}, "/zh": {"zh", "/"}, "/zh/": {"zh", "/"}, "/": {"", "/"},
		"/zh//admin": {"zh", "//admin"}, "//evil": {"", "/evil"}, "": {"", ""}, "*": {"", "*"},
	} {
		if code, rest := SplitURLLanguage(path); code != want[0] || rest != want[1] {
			t.Errorf("SplitURLLanguage(%q) = %q, %q, want %q", path, code, rest, want)
		}
	}
}

func TestURLLanguageOfARequest(t *testing.T) {
	plain := httptest.NewRequest(http.MethodGet, "/zh/a%2Fb?q=1", nil)
	if code, known := URLLanguage(plain); code != "" || known {
		t.Fatalf("unexamined request: %q, %v", code, known)
	}
	r := WithURLLanguage(plain, "zh")
	if code, known := URLLanguage(r); code != "zh" || !known || URLLanguagePrefix(r) != "/zh" {
		t.Fatalf("language = %q, %v, prefix %q", code, known, URLLanguagePrefix(r))
	}
	if got := r.URL.RequestURI(); got != "/a%2Fb?q=1" {
		t.Errorf("routed URL = %s", got)
	}
	if got := plain.URL.RequestURI(); got != "/zh/a%2Fb?q=1" {
		t.Errorf("the caller's request changed to %s", got)
	}
	UseRequestedPath(r)
	if got := r.URL.RequestURI(); got != "/zh/a%2Fb?q=1" {
		t.Errorf("requested URL = %s", got)
	}
	UseRoutedPath(r)
	UseRoutedPath(r)
	if got := r.URL.RequestURI(); got != "/a%2Fb?q=1" {
		t.Errorf("routed URL again = %s", got)
	}

	r = WithURLLanguage(httptest.NewRequest(http.MethodGet, "/cart", nil), "")
	UseRequestedPath(r)
	UseRoutedPath(r)
	if code, known := URLLanguage(r); code != "" || !known || URLLanguagePrefix(r) != "" || r.URL.Path != "/cart" {
		t.Errorf("no prefix: %q, %v, path %s", code, known, r.URL.Path)
	}
}
