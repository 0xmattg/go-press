// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	coreI18n "github.com/0xmattg/go-press/core/i18n"
)

func TestSafeReturnToRejectsExternalAndAuthPaths(t *testing.T) {
	for _, raw := range []string{"https://evil.example", "//evil.example", "/auth/provider/callback", "/login", "/logout", "/zh/login", "/zh-CN/logout", "/zh/auth/provider/callback", "/ok\r\nLocation: https://evil.example"} {
		if got := SafeReturnTo(raw, "/fallback"); got != "/fallback" {
			t.Errorf("SafeReturnTo(%q) = %q", raw, got)
		}
	}
	for _, raw := range []string{"/products?page=2", "/zh/products?page=2", "/zh", "/docs/login"} {
		if got := SafeReturnTo(raw, "/"); got != raw {
			t.Errorf("SafeReturnTo(%q) = %q, want it unchanged", raw, got)
		}
	}
}

// A visitor who signs in from a Chinese page signs in on a Chinese page and
// comes back to the one they left.
func TestLoginURLKeepsTheLanguageOfThePage(t *testing.T) {
	for _, tc := range []struct{ code, path, login, provider string }{
		{"zh", "/zh/store?q=a", "/zh/login?return_to=%2Fzh%2Fstore%3Fq%3Da", "/auth/test/start?return_to=%2Fzh%2Fstore%3Fq%3Da"},
		{"zh", "/zh/login", "/zh/login?return_to=%2Fzh%2F", "/auth/test/start?return_to=%2Fzh%2F"},
		{"", "/store", "/login?return_to=%2Fstore", "/auth/test/start?return_to=%2Fstore"},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = coreI18n.WithURLLanguage(httptest.NewRequest(http.MethodGet, tc.path, nil), tc.code)
		if got := LoginURL(c); got != tc.login {
			t.Errorf("%s: login URL = %q, want %q", tc.path, got, tc.login)
		}
		if got := LoginProviderURL("/auth/test/start", c); got != tc.provider {
			t.Errorf("%s: provider URL = %q, want %q", tc.path, got, tc.provider)
		}
	}
}

func TestPublicLoginPageLanguage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	auth := NewPublicAuth(nil, nil, NewProviderRegistry(), NewRegistrationPolicy(optionMap{}, NewRBAC()), false, nil)
	for _, tc := range []struct{ name, siteLang, code, path, lang, text string }{
		{"default", "en", "", "/login", "en", "Choose a sign-in method."},
		{"prefix", "zh", "zh", "/zh/login", "zh-CN", "请选择登录方式。"},
		{"Chinese site", "zh-CN", "", "/login?return_to=/new/arrivals", "zh-CN", "请选择登录方式。"},
		{"back from a provider", "en", "", "/login?error=authentication_failed&return_to=/zh/cart", "zh-CN", "登录没有完成，请重试。"},
		{"language core has no page in", "ja", "ja", "/ja/login", "en", "Choose a sign-in method."},
	} {
		router := gin.New()
		router.Use(func(c *gin.Context) { c.Set(coreI18n.CtxKeyLang, tc.siteLang) })
		auth.RegisterRoutes(router)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, coreI18n.WithURLLanguage(httptest.NewRequest(http.MethodGet, tc.path, nil), tc.code))
		body := recorder.Body.String()
		if recorder.Code != http.StatusOK || !strings.Contains(body, `<html lang="`+tc.lang+`">`) || !strings.Contains(body, tc.text) {
			t.Errorf("%s: status %d, want %s with %q: %s", tc.name, recorder.Code, tc.lang, tc.text, body)
		}
	}
}

func TestLoginPageTranslationsHaveTheSameKeys(t *testing.T) {
	en, zh := publicAuthMessages["en"], publicAuthMessages["zh-CN"]
	if len(en) == 0 || len(en) != len(zh) {
		t.Fatalf("en has %d messages, zh-CN %d", len(en), len(zh))
	}
	for key := range en {
		if zh[key] == "" {
			t.Errorf("zh-CN has no %s", key)
		}
	}
}

func TestLoginProviderURLPreservesCurrentRequestAndRejectsExternalProvider(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/en/store?q=headphones", nil)
	if got := LoginProviderURL("/auth/test/start", c); got != "/auth/test/start?return_to=%2Fen%2Fstore%3Fq%3Dheadphones" {
		t.Fatalf("provider URL = %q", got)
	}
	if got := LoginProviderURL("https://evil.example/login", c); got != "/login?return_to=%2Fen%2Fstore%3Fq%3Dheadphones" {
		t.Fatalf("unsafe provider fallback = %q", got)
	}
}

func TestPublicLoginPageListsRegisteredProviders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registry := NewProviderRegistry()
	if err := registry.Register(ProviderDescriptor{ID: "test", Label: "Test Identity", BeginURL: "/auth/test/start", IconURL: "/auth/test/icon.svg"}); err != nil {
		t.Fatal(err)
	}
	auth := NewPublicAuth(nil, nil, registry, NewRegistrationPolicy(optionMap{}, NewRBAC()), false, func() string { return "Example Site" })
	router := gin.New()
	auth.RegisterRoutes(router)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/login?return_to=%2Faccount", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "Continue with Test Identity") || !strings.Contains(body, "/auth/test/start?return_to=%2Faccount") || !strings.Contains(body, `src="/auth/test/icon.svg"`) {
		t.Fatalf("provider login page missing expected link: %s", body)
	}
}

func TestPublicLogoutRejectsCrossOriginRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	auth := NewPublicAuth(nil, nil, NewProviderRegistry(), NewRegistrationPolicy(optionMap{}, NewRBAC()), false, nil)
	router := gin.New()
	auth.RegisterRoutes(router)
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.Host = "site.example"
	req.Header.Set("Origin", "https://evil.example")
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusForbidden)
	}
}

func TestIdentityBindingRequiresAuthenticatedContextUser(t *testing.T) {
	auth := NewPublicAuth(nil, nil, nil, nil, false, nil)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if _, err := auth.LinkVerifiedIdentity(c, VerifiedIdentity{}); err != ErrAuthenticationRequired {
		t.Fatalf("LinkVerifiedIdentity() error = %v", err)
	}
	if err := auth.UnlinkIdentity(c, 42); err != ErrAuthenticationRequired {
		t.Fatalf("UnlinkIdentity() error = %v", err)
	}
}

func TestPublicLoginPageOnlyDisplaysKnownErrorCodes(t *testing.T) {
	auth := NewPublicAuth(nil, nil, NewProviderRegistry(), NewRegistrationPolicy(optionMap{}, NewRBAC()), false, nil)
	router := gin.New()
	auth.RegisterRoutes(router)

	for _, test := range []struct {
		query string
		want  string
	}{
		{query: "registration_disabled", want: "new registrations are currently disabled"},
		{query: "<script>alert(1)</script>", want: ""},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/login?error="+url.QueryEscape(test.query), nil))
		if test.want != "" && !strings.Contains(recorder.Body.String(), test.want) {
			t.Fatalf("known error missing from response: %s", recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), test.query) {
			t.Fatalf("untrusted error code reflected in response: %s", recorder.Body.String())
		}
	}
}

func TestPublicLoginPageReturnsOptInDialogErrorsToSameSitePage(t *testing.T) {
	auth := NewPublicAuth(nil, nil, NewProviderRegistry(), NewRegistrationPolicy(optionMap{}, NewRBAC()), false, nil)
	router := gin.New()
	auth.RegisterRoutes(router)

	recorder := httptest.NewRecorder()
	target := "/docs?q=api&auth_dialog=1"
	requestURL := "/login?error=authentication_failed&return_to=" + url.QueryEscape(target)
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, requestURL, nil))

	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusSeeOther)
	}
	if location := recorder.Header().Get("Location"); location != "/docs?auth_error=authentication_failed&q=api" {
		t.Fatalf("redirect = %q", location)
	}
}

func TestPublicLoginPageDoesNotReturnDialogErrorsToUnsafeOrUnmarkedTargets(t *testing.T) {
	auth := NewPublicAuth(nil, nil, NewProviderRegistry(), NewRegistrationPolicy(optionMap{}, NewRBAC()), false, nil)
	router := gin.New()
	auth.RegisterRoutes(router)

	for _, returnTo := range []string{
		"https://evil.example/?auth_dialog=1",
		"/docs",
		"/docs?auth_dialog=1",
	} {
		errorCode := "authentication_failed"
		if strings.Contains(returnTo, "/docs?") {
			errorCode = "unknown_error"
		}
		recorder := httptest.NewRecorder()
		requestURL := "/login?error=" + url.QueryEscape(errorCode) + "&return_to=" + url.QueryEscape(returnTo)
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, requestURL, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("return_to=%q status = %d, want standalone login page", returnTo, recorder.Code)
		}
	}
}
