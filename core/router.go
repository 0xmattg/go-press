// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

// HTTP routing.
//
// A request passes three steps. Handler takes the language prefix off the
// path. The Gin router built by SetupRouter runs the global middleware and the
// routes registered by core and plugins. Every other path goes to
// themeDispatcher, which hands it to the active theme.

package core

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/0xmattg/go-press/config"
	"github.com/0xmattg/go-press/core/admin"
	"github.com/0xmattg/go-press/core/api"
	"github.com/0xmattg/go-press/core/cache"
	"github.com/0xmattg/go-press/core/hook"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/pkg/logger"
	"github.com/0xmattg/go-press/pkg/middleware"

	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

// SetupRouter creates the Gin router with a front-controller dispatcher.
//
// Theme routes are not registered directly on Gin. Instead, a catch-all NoRoute
// handler delegates front-end requests to the active theme at runtime. This is
// what makes theme switching possible without restarting the process.
func (e *Engine) SetupRouter() *gin.Engine {
	if e.Config.Server.Mode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	r.Use(requestedPathMiddleware, gin.Logger(), gin.Recovery())
	applyTrustedProxies(r, e.Config.Server.TrustedProxyList())

	// Global middleware
	r.Use(middleware.SecurityHeaders())
	// The theme package policy goes before the page cache, which stores
	// bodies only, so cached responses carry it too.
	r.Use(e.contentSecurityPolicyMiddleware())
	r.Use(middleware.CacheControl())

	// Redirect middleware (301/302 from DB, in-memory lookup)
	if e.Redirects != nil {
		r.Use(e.Redirects.Middleware())
	}
	r.Use(routedPathMiddleware)

	// Core i18n middleware (sets default localizer; multilang plugin may override via middleware.early)
	if e.I18n != nil {
		r.Use(e.I18n.Middleware())
	}

	// Page cache middleware (only effective when cache is available)
	// Fire early middleware hook (runs BEFORE page cache — for plugins like multilang)
	e.Hooks.DoAction(context.Background(), "middleware.early", r)
	// LEGACY(taxonomy-url-prefix): see rewrite.Engine.RenamedTaxonomyPath.
	r.Use(e.redirectRenamedTaxonomy)
	if e.FrontendAuth != nil {
		r.Use(e.FrontendAuth.Middleware())
	}

	r.Use(e.poweredByMiddleware())

	if !e.Cache.IsNoop() {
		r.Use(cache.PageCacheMiddleware(e.Cache, 10*time.Minute))
		logger.Info("Page cache middleware enabled")
	}

	// Liveness (engine-level): the process is up and serving HTTP. Readiness,
	// which also checks required dependencies, is served at /readyz.
	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"status": "ok",
			"theme":  e.ActiveThemeName(),
			"cache":  !e.Cache.IsNoop(),
			"time":   time.Now().Format(time.RFC3339),
		})
	})

	r.GET("/readyz", e.serveReadiness)
	r.HEAD("/readyz", e.serveReadiness)

	// XML Sitemap (shared generator on engine — plugins may register transformers)
	serveSitemap := e.Sitemap.Handler()
	r.GET("/sitemap.xml", serveSitemap)
	r.HEAD("/sitemap.xml", serveSitemap)

	// robots.txt and llms.txt: the site owner's own file wins. Without one,
	// robots.txt allows everything and llms.txt does not exist.
	serveRobots := func(c *gin.Context) {
		if e.serveSiteTextFile(c, "robots.txt") {
			return
		}
		c.Header("Content-Type", "text/plain")
		c.String(http.StatusOK, "User-agent: *\nAllow: /\nSitemap: %s/sitemap.xml\n", e.Config.Site.URL)
	}
	r.GET("/robots.txt", serveRobots)
	r.HEAD("/robots.txt", serveRobots)
	serveLLMs := func(c *gin.Context) {
		if !e.serveSiteTextFile(c, "llms.txt") {
			e.themeDispatcher(c)
		}
	}
	r.GET("/llms.txt", serveLLMs)
	r.HEAD("/llms.txt", serveLLMs)

	// Site favicon generated from the site_icon setting.
	serveFavicon := func(c *gin.Context) {
		c.File(e.SitePublicPath("favicon.ico"))
	}
	r.GET("/favicon.ico", serveFavicon)
	r.HEAD("/favicon.ico", serveFavicon)

	// All static files through a unified handler
	r.GET("/static/*filepath", e.serveStatic)
	r.HEAD("/static/*filepath", e.serveStatic)

	// Core public authentication routes. Provider-specific /auth/* routes are
	// registered later by active plugins through routes.register.
	if e.FrontendAuth != nil {
		e.FrontendAuth.RegisterRoutes(r)
		// A signed-in member's profile form (display name, bio, avatar).
		r.POST(AccountProfilePath, e.handleAccountProfile)
	}

	// REST API (/api/v1/...)
	apiGroup := r.Group("/api/v1")
	apiGroup.Use(api.CORSMiddleware("*"))
	if e.apiLimiter == nil {
		e.apiLimiter = api.NewRateLimiter(100, 1*time.Minute)
	}
	apiGroup.Use(e.apiLimiter.Middleware())
	// API Key auth — pass-through when no keys configured
	apiKeyMap := make(map[string]bool, len(e.Config.CMS.APIKeys))
	for _, k := range e.Config.CMS.APIKeys {
		apiKeyMap[k] = true
	}
	apiGroup.Use(api.APIKeyAuth(apiKeyMap))
	apiGroup.Use(api.JWTAuth(e.Auth))
	{
		apiHandler := api.NewHandler(e.Registry, e.Content, e.Taxonomy)
		apiHandler.RegisterRoutes(apiGroup)
		apiGroup.GET("/types", apiHandler.Types)
	}

	// Apply admin routes
	if e.Admin != nil {
		admin.SetupRoutes(r, e.Admin, e.Auth, e.Registry)
	}

	// Fire hook for additional route registration
	e.Hooks.DoAction(context.Background(), "routes.register", r)

	// Swagger API documentation UI
	r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler,
		ginSwagger.URL("/swagger/doc.json"),
		ginSwagger.DefaultModelsExpandDepth(-1),
	))

	// Front-end catch-all: delegate to active theme
	r.NoRoute(e.themeDispatcher)

	e.Router = r
	return r
}

// Handler returns the site as an http.Handler. Serve this rather than Router:
// Gin chooses a route by the URL before any middleware runs, so a language
// prefix has to be taken off first. Without it, a page that core or a plugin
// registers at /cart does not exist at /zh/cart.
//
// The handler belongs to the current Router. After a rebuild, OnRouterRebuild
// receives the next one.
func (e *Engine) Handler() http.Handler {
	if e.Router == nil {
		e.SetupRouter()
	}
	router := e.Router
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, e.routeByLanguage(r))
	})
}

// rebuildRouter reapplies every active extension's middleware and route hooks,
// then publishes the replacement handler to the running server.
func (e *Engine) rebuildRouter() {
	e.SetupRouter()
	if e.OnRouterRebuild != nil {
		e.OnRouterRebuild(e.Handler())
	}
}

// applyTrustedProxies limits which peers may report the client address through
// X-Forwarded-For / X-Real-IP. Gin trusts every peer by default, which lets any
// client spoof c.ClientIP() and evade IP-keyed throttles such as the admin
// login limiter. An invalid list falls back to loopback-only so a typo never
// reopens spoofing.
func applyTrustedProxies(r *gin.Engine, proxies []string) {
	if err := r.SetTrustedProxies(proxies); err != nil {
		logger.Error("Invalid server.trusted_proxies; trusting loopback only", "error", err)
		_ = r.SetTrustedProxies(config.DefaultTrustedProxies)
	}
}

// themeDispatcher is the NoRoute handler that delegates front-end requests
// to the currently active theme. This enables runtime theme switching.
func (e *Engine) themeDispatcher(c *gin.Context) {
	// Skip API and admin paths — they are handled by registered routes
	path := c.Request.URL.Path
	if strings.HasPrefix(path, "/admin") || strings.HasPrefix(path, "/api/") {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}

	theme := e.ActiveTheme()
	if theme == nil {
		c.String(http.StatusServiceUnavailable, "No active theme")
		return
	}

	theme.ServeHTTP(c)
}

// redirectRenamedTaxonomy sends a term page asked for by the taxonomy's name
// to the page under its URL prefix, keeping the language and the query.
//
// LEGACY(taxonomy-url-prefix): see rewrite.Engine.RenamedTaxonomyPath.
func (e *Engine) redirectRenamedTaxonomy(c *gin.Context) {
	if e.Rewrite == nil || (c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead) {
		return
	}
	path, renamed := e.Rewrite.RenamedTaxonomyPath(c.Request.URL.Path)
	if !renamed {
		return
	}
	target := url.URL{Path: coreI18n.URLLanguagePrefix(c.Request) + path, RawQuery: c.Request.URL.RawQuery}
	c.Redirect(http.StatusMovedPermanently, target.String())
	c.Abort()
}

// serveSiteTextFile answers with a UTF-8 text file from the site's public
// directory. It reports false, and writes nothing, when there is no such file.
func (e *Engine) serveSiteTextFile(c *gin.Context, name string) bool {
	path := e.SitePublicPath(name)
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return false
	}
	c.Header("Content-Type", "text/plain; charset=utf-8")
	c.File(path)
	return true
}

// singleLanguagePaths have one address whatever the visitor's language: the
// admin area, machine endpoints and files. /zh/admin is not the admin area.
var singleLanguagePaths = []string{
	"/admin", "/api", "/auth", "/static", "/swagger",
	"/health", "/readyz", "/sitemap.xml", "/robots.txt", "/llms.txt", "/favicon.ico",
}

// routeByLanguage records the request's language prefix, if a plugin claims
// it, and returns the request with the path to route by.
func (e *Engine) routeByLanguage(r *http.Request) *http.Request {
	code := e.urlLanguage(r.URL.Path)
	prefixed := coreI18n.WithURLLanguage(r, code)
	if code != "" {
		// Gin redirects /cart/ to /cart by itself, before any middleware.
		// This header is how it learns what the public URL starts with.
		prefixed.Header = r.Header.Clone()
		prefixed.Header.Set("X-Forwarded-Prefix", "/"+code)
	}
	return prefixed
}

func (e *Engine) urlLanguage(path string) string {
	code, rest := coreI18n.SplitURLLanguage(path)
	if code == "" || isSingleLanguagePath("/"+code) || isSingleLanguagePath(rest) {
		return ""
	}
	if claimed, _ := e.Hooks.ApplyFilter(hook.URLLanguagePrefix, false, code).(bool); !claimed {
		return ""
	}
	return code
}

func isSingleLanguagePath(path string) bool {
	for _, p := range singleLanguagePaths {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// The request log and the redirect rules use the address the visitor asked
// for. Everything after them sees the path Gin routed by, so a check on the
// path always judges the page that is being served.
func requestedPathMiddleware(c *gin.Context) {
	coreI18n.UseRequestedPath(c.Request)
	c.Next()
}

func routedPathMiddleware(c *gin.Context) {
	coreI18n.UseRoutedPath(c.Request)
	c.Next()
}
