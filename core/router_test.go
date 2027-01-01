// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/0xmattg/go-press/config"
	"github.com/0xmattg/go-press/core/cache"
	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/hook"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/rewrite"
	"github.com/0xmattg/go-press/core/user"
)

// languageRoutesEngine is an engine with a language plugin that knows zh, a
// plugin page, and a guard that decides by the path, as cache and access rules
// of plugins do. Every filter call is recorded in asked.
func languageRoutesEngine(t *testing.T, asked *[]string) *Engine {
	t.Helper()
	registry := content.NewRegistry()
	e := &Engine{
		Config:   &config.Config{},
		Hooks:    hook.New(),
		Cache:    cache.NewNoopManager(),
		Registry: registry,
		Auth:     user.NewAuth("language-routes-test-secret", 1, nil),
		I18n:     coreI18n.NewManager("en"),
		Sitemap:  rewrite.NewSitemapGenerator("https://example.test", registry, content.NewRepository(nil), rewrite.NewEngine(registry)),
	}
	e.Hooks.AddFilter(hook.URLLanguagePrefix, func(value interface{}, args ...interface{}) interface{} {
		code, _ := args[0].(string)
		*asked = append(*asked, code)
		return value == true || code == "zh"
	}, 10)
	e.Hooks.AddAction("middleware.early", func(_ context.Context, args ...interface{}) {
		args[0].(*gin.Engine).Use(func(c *gin.Context) {
			c.Header("X-Seen-Path", c.Request.URL.Path)
			if strings.HasPrefix(c.Request.URL.Path, "/private") {
				c.AbortWithStatus(http.StatusForbidden)
			}
		})
	}, 10)
	e.Hooks.AddAction("routes.register", func(_ context.Context, args ...interface{}) {
		r := args[0].(*gin.Engine)
		page := func(c *gin.Context) {
			code, _ := coreI18n.URLLanguage(c.Request)
			c.String(http.StatusOK, "page %s lang=%s id=%s", c.FullPath(), code, c.Param("id"))
		}
		for _, path := range []string{"/cart", "/orders/:id", "/private", "/admin/tool"} {
			r.GET(path, page)
			r.POST(path, page)
		}
	}, 10)
	e.SetupRouter()
	t.Cleanup(e.apiLimiter.Stop)
	return e
}

// noTheme is the answer to requests no route matches: they are the theme's,
// and this engine has none.
const noTheme = "No active theme"

func TestPagesRegisteredOnTheRouterExistInEveryLanguage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var asked []string
	h := languageRoutesEngine(t, &asked).Handler()
	for _, tc := range []struct {
		method, path   string
		status         int
		body, seen, to string
	}{
		{http.MethodGet, "/cart", 200, "page /cart lang= id=", "/cart", ""},
		{http.MethodGet, "/zh/cart", 200, "page /cart lang=zh id=", "/cart", ""},
		{http.MethodPost, "/zh/cart", 200, "page /cart lang=zh id=", "/cart", ""},
		{http.MethodGet, "/zh/orders/7?key=a", 200, "page /orders/:id lang=zh id=7", "/orders/7", ""},
		// Gin's own redirect keeps the language.
		{http.MethodGet, "/zh/cart/", 301, "", "", "/zh/cart"},
		{http.MethodGet, "/cart/", 301, "", "", "/cart"},
		// A check on the path covers the page in every language.
		{http.MethodGet, "/private", 403, "", "/private", ""},
		{http.MethodGet, "/zh/private", 403, "", "/private", ""},
		// Only one prefix, only a known one.
		{http.MethodGet, "/zh/zh/cart", 503, noTheme, "/zh/cart", ""},
		{http.MethodGet, "/fr/cart", 503, noTheme, "/fr/cart", ""},
		// Addresses with a single language.
		{http.MethodGet, "/zh/admin/tool", 503, noTheme, "/zh/admin/tool", ""},
		{http.MethodGet, "/zh/api/v1/types", 503, noTheme, "/zh/api/v1/types", ""},
		{http.MethodGet, "/zh/health", 503, noTheme, "/zh/health", ""},
		{http.MethodGet, "/health", 200, "", "/health", ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) {
			t.Errorf("%s %s: status %d, body %.80q, want %d %q", tc.method, tc.path, w.Code, w.Body.String(), tc.status, tc.body)
		}
		if got := w.Header().Get("X-Seen-Path"); got != tc.seen {
			t.Errorf("%s %s: plugin middleware saw %q, want %q", tc.method, tc.path, got, tc.seen)
		}
		if got := w.Header().Get("Location"); got != tc.to {
			t.Errorf("%s %s: redirected to %q, want %q", tc.method, tc.path, got, tc.to)
		}
	}
	for _, code := range asked {
		if isSingleLanguagePath("/" + code) {
			t.Errorf("the language plugin was asked about /%s", code)
		}
	}
}

// Redirect rules are written for the address visitors use, prefix included.
func TestMiddlewareUpToTheRedirectRulesSeesTheRequestedPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var before, after string
	r := gin.New()
	r.Use(requestedPathMiddleware)
	r.Use(func(c *gin.Context) { before = c.Request.URL.Path })
	r.Use(routedPathMiddleware)
	r.GET("/cart", func(c *gin.Context) { after = c.Request.URL.Path })
	r.ServeHTTP(httptest.NewRecorder(), coreI18n.WithURLLanguage(httptest.NewRequest(http.MethodGet, "/zh/cart", nil), "zh"))
	if before != "/zh/cart" || after != "/cart" {
		t.Errorf("before the rules' end %q, after it %q", before, after)
	}
}

// Without a language plugin nothing claims the prefix.
func TestLanguagePrefixNeedsAPlugin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var asked []string
	e := languageRoutesEngine(t, &asked)
	e.Hooks = hook.New()
	w := httptest.NewRecorder()
	e.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/zh/cart", nil))
	if !strings.Contains(w.Body.String(), noTheme) {
		t.Errorf("status %d, body %q, want the theme to be asked", w.Code, w.Body.String())
	}
}

func TestRouterRebuildPublishesTheLanguageAwareHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var asked []string
	e := languageRoutesEngine(t, &asked)
	var published http.Handler
	e.OnRouterRebuild = func(h http.Handler) { published = h }
	e.rebuildRouter()
	w := httptest.NewRecorder()
	published.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/zh/cart", nil))
	if w.Code != http.StatusOK {
		t.Errorf("status %d after a rebuild, want 200", w.Code)
	}
}

func TestFormerTermPagesMoveToTheURLPrefix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var asked []string
	e := languageRoutesEngine(t, &asked)
	e.Registry.RegisterTaxonomy(content.TaxonomyDef{Name: "item_cat", RewriteSlug: "item-category"})
	e.Registry.RegisterTaxonomy(content.TaxonomyDef{Name: "category"})
	e.Rewrite = rewrite.NewEngine(e.Registry)
	h := e.Handler()
	for _, tc := range []struct{ method, path, to string }{
		{http.MethodGet, "/item_cat/hepa", "/item-category/hepa"},
		{http.MethodHead, "/item_cat/hepa", "/item-category/hepa"},
		{http.MethodGet, "/zh/item_cat/hepa?page=2&q=a%20b", "/zh/item-category/hepa?page=2&q=a%20b"},
		{http.MethodGet, "/item_cat/%E8%BF%87%E6%BB%A4", "/item-category/%E8%BF%87%E6%BB%A4"},
		{http.MethodPost, "/item_cat/hepa", ""},
		{http.MethodGet, "/item-category/hepa", ""},
		{http.MethodGet, "/category/hepa", ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if got := w.Header().Get("Location"); got != tc.to {
			t.Errorf("%s %s: redirected to %q, want %q", tc.method, tc.path, got, tc.to)
		}
		if tc.to != "" && w.Code != http.StatusMovedPermanently {
			t.Errorf("%s %s: status %d, want 301", tc.method, tc.path, w.Code)
		}
	}
}

func TestSiteTextFilesReplaceTheDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var asked []string
	e := languageRoutesEngine(t, &asked)
	e.SiteDir = t.TempDir()
	e.Config.Site.URL = "https://example.test"
	h := e.Handler()
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	if w := get("/robots.txt"); w.Code != 200 || !strings.Contains(w.Body.String(), "Sitemap: https://example.test/sitemap.xml") {
		t.Errorf("default robots.txt: %d %q", w.Code, w.Body.String())
	}
	if w := get("/llms.txt"); w.Code == 200 || !strings.Contains(w.Body.String(), noTheme) {
		t.Errorf("llms.txt without a file: %d %q, want the theme's answer", w.Code, w.Body.String())
	}
	if err := os.MkdirAll(e.SitePublicPath(), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"robots.txt": "User-agent: *\nDisallow: /private\n", "llms.txt": "# 示例站\n"} {
		if err := os.WriteFile(e.SitePublicPath(name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		w := get("/" + name)
		if w.Code != 200 || w.Body.String() != text || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%s: %d %q %q", name, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
	}
}
