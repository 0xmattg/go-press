// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

// Engine assembly and runtime lifecycle.
//
// Engine is the composition root of a GoPress site. New wires every
// long-lived service in dependency order (cache tiers, hook bus, content
// registry, repositories and command services, the Agent runtime, URL/SEO
// services, admin JWT auth, and public authentication) without loading
// themes, plugins, or routes. BuildAndBootstrap (bootstrap.go) then drives the
// boot sequence: Migrate, optional seed, Bootstrap, LoadAllThemes,
// LoadAllPlugins, ReconcileActiveThemeDependencies, SetupAdmin, SetupRouter,
// and MarkReady.
//
// The content registry is rebuilt, never patched. Activating a theme clears
// it, re-registers the core types (page, post, contact_message, category,
// tag), loads the theme's embedded theme.toml, and fires
// content.register_types so active plugins can contribute types that survive
// theme switches. SwitchTheme, the admin plugin toggles, and
// RefreshActiveTheme all funnel through that path and finish by rebuilding the
// Gin router, which the running server adopts through OnRouterRebuild and
// HandlerSwitcher without a restart.
//
// Front-end pages are never registered as Gin routes. SetupRouter registers
// framework endpoints (health, readiness, sitemap, static files, REST, admin,
// and plugin routes from routes.register) and leaves every other path to a
// NoRoute dispatcher that hands the request to whichever theme is active at
// that moment.
//
// lifecycleMu serializes theme switches, plugin toggles, and plugin shutdown
// so registry and router rebuilds never interleave; mu guards the active theme
// name and the HTTP server. Shutdown runs the boot order in reverse so
// producers stop before the queues and connections they feed are closed.
//
// Themes and plugins should use the narrow accessor methods at the end of this
// file, or the theme.App and plugin capability interfaces, instead of reaching
// into Engine fields.

package core

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/0xmattg/go-press/config"
	"github.com/0xmattg/go-press/core/admin"
	coreAgent "github.com/0xmattg/go-press/core/agent"
	"github.com/0xmattg/go-press/core/api"
	"github.com/0xmattg/go-press/core/audit"
	"github.com/0xmattg/go-press/core/cache"
	"github.com/0xmattg/go-press/core/comment"
	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/extension"
	"github.com/0xmattg/go-press/core/frontend"
	"github.com/0xmattg/go-press/core/hook"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	coreMail "github.com/0xmattg/go-press/core/mail"
	"github.com/0xmattg/go-press/core/media"
	"github.com/0xmattg/go-press/core/menu"
	"github.com/0xmattg/go-press/core/mfa"
	"github.com/0xmattg/go-press/core/notification"
	"github.com/0xmattg/go-press/core/option"
	"github.com/0xmattg/go-press/core/plugin"
	"github.com/0xmattg/go-press/core/rewrite"
	"github.com/0xmattg/go-press/core/shortcode"
	"github.com/0xmattg/go-press/core/taxonomy"
	coreTheme "github.com/0xmattg/go-press/core/theme"
	"github.com/0xmattg/go-press/core/updatecheck"
	"github.com/0xmattg/go-press/core/user"
	"github.com/0xmattg/go-press/core/widget"
	"github.com/0xmattg/go-press/core/worker"
	"github.com/0xmattg/go-press/pkg/logger"
	"github.com/0xmattg/go-press/pkg/middleware"
	"github.com/0xmattg/go-press/pkg/semver"
	"github.com/0xmattg/go-press/version"

	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

// ThemeInfo is the normalized theme summary shown by admin screens.
//
// Engine builds this from registered theme instances rather than reading
// theme.toml directly so the admin view reflects the runtime theme contract:
// metadata methods, active slug, and optional capabilities such as settings or
// demo data.
type ThemeInfo struct {
	Name        string
	Slug        string
	Version     string
	Description string
	Author      string
	Active      bool
	// LogoSVG is the theme's sanitized inline SVG logo, or "" when the theme
	// provides no static/logo.svg. Safe to inline into admin pages.
	LogoSVG string
}

// ThemeFallback describes a boot that could not use the configured theme
// and activated another one. The saved active_theme option is left alone,
// so the configured theme is used again once it loads.
type ThemeFallback struct {
	// Requested is the configured theme (active_theme, else site.theme);
	// empty when neither is set.
	Requested string
	// Used is the theme actually activated.
	Used string
	// Reason is why Requested could not be activated.
	Reason string
}

// ThemeLoadIssue is a compiled-in theme whose factory failed, so it is not
// available.
type ThemeLoadIssue struct {
	Slug   string
	Reason string
}

// Engine is the main GoPress application container.
//
// A single Engine instance owns the process-wide runtime state for one site:
// database access, content model registry, hooks, caches, workers, repositories,
// URL/SEO services, active theme, plugin manager, admin handler, and Gin router.
// Packages outside core should prefer the narrower interfaces exposed by their
// domain packages (for example theme.App or plugin.App) when possible.
type Engine struct {
	Config *config.Config
	DB     *gorm.DB

	// SiteDir is the directory containing the active site's config.toml.
	// Site-scoped generated files should be written under this directory, not
	// into the shared application root.
	SiteDir    string
	ConfigPath string

	// Core subsystems are long-lived services shared by admin, themes, plugins,
	// REST APIs, and front-end rendering.
	Hooks    *hook.Bus
	Registry *content.Registry
	// Shortcodes expands [name]...[/name] tags in rendered content. Plugins
	// register handlers on activate and unregister them on deactivate.
	Shortcodes *shortcode.Registry
	// Widgets is the catalog of widget types extensions offer for theme
	// widget areas; the widgets plugin stores and renders the instances.
	Widgets *widget.Registry
	Options *option.Store
	Menus   *menu.Store
	RBAC    *user.RBAC
	Cache   *cache.Manager
	Workers *worker.Pool
	Sched   *worker.Scheduler
	Mail    *coreMail.Service
	Updates *updatecheck.Service
	Audit   *audit.Service
	// Market fetches and verifies the extension market catalog. It is set by
	// BuildAndBootstrap and is never nil there; check Market.Enabled before
	// offering market features.
	Market *extension.Market
	// ExtStore records the installed extension packages; Market shares it.
	// PackageArchives holds their original zip files under
	// <SiteDir>/packages/archives. Both are set by BuildAndBootstrap; when
	// either is nil the site has no installed packages.
	ExtStore        *extension.Store
	PackageArchives *extension.Archives

	// Agent foundation is protocol-neutral. Network transports such as MCP are
	// optional plugins that consume these services through plugin.AgentHost.
	AgentTools       *coreAgent.Registry
	AgentExec        *coreAgent.Executor
	AgentCredentials *coreAgent.CredentialService
	AgentIdempotency *coreAgent.IdempotencyStore
	AgentAudit       *coreAgent.AuditStore
	AgentPolicy      *coreAgent.Policy

	// URL / SEO services derive public routes, metadata, redirects, and sitemap
	// entries from the content registry and repositories.
	Rewrite   *rewrite.Engine
	Redirects *rewrite.RedirectManager
	SEO       *rewrite.SEOBuilder
	Sitemap   *rewrite.SitemapGenerator

	// Repositories are thin data access layers. Higher-level workflows should
	// still go through services where those exist, especially in admin code.
	Content           *content.Repository
	ContentCommands   *content.CommandService
	TaxonomyCommands  *taxonomy.CommandService
	Comments          *comment.Service
	Taxonomy          *taxonomy.Repository
	Users             *user.Repository
	Identities        *user.IdentityRepository
	UserSessions      *user.SessionRepository
	Media             *media.Repository
	PublicSubmissions *content.PublicSubmissionService

	// Auth handles admin/session JWT concerns.
	Auth *user.Auth
	// MFA is two-step verification for admin accounts (nil without a
	// database). Plugins protect sensitive routes with RequireSecondFactor.
	MFA *mfa.Service

	// Public authentication is provider-neutral. Plugins register verified
	// identity methods through this core-owned runtime.
	RegistrationPolicy *user.RegistrationPolicy
	IdentityBroker     *user.IdentityBroker
	AuthProviders      *user.ProviderRegistry
	FrontendAuth       *user.PublicAuth

	// I18n is always available. The multilang plugin can layer request language
	// detection and database overrides on top of this base manager.
	I18n *coreI18n.Manager

	// Theme and plugin runtime state. mu guards themes, activeThemeName,
	// themeLoadIssues and themeFallback. The themes map is copy-on-write: once
	// published it is never modified, so a snapshot read under mu can be
	// used after unlocking. Writers also hold lifecycleMu.
	mu                    sync.RWMutex
	lifecycleMu           sync.Mutex                 // serializes theme switches, plugin toggles and theme set changes
	themes                map[string]coreTheme.Theme // all usable theme instances, compiled in or added at runtime
	activeThemeName       string                     // slug of the currently active theme
	themeLoadIssues       map[string]string          // compiled-in themes that failed to build, slug → reason
	previewLoadIssues     map[string]string          // preview theme packages that failed to load, slug or path → reason
	installedLoadIssues   map[string]string          // installed theme packages that failed to load, slug → reason
	themeFallback         *ThemeFallback             // set when boot could not use the configured theme
	PluginManager         *plugin.Manager
	themeSubmissionGrants []user.CapabilityGrant
	// previewThemePackages are theme packages (.zip archives or source
	// directories) loaded at boot for local development; see
	// BootstrapOptions.ThemePackages.
	previewThemePackages []string
	// packageReloadMu lets one ReloadThemePackages run at a time.
	packageReloadMu sync.Mutex
	// packageInstallMu serializes the writes of package installs,
	// upgrades, rollbacks and uninstalls.
	packageInstallMu sync.Mutex
	// themeCSP is the Content-Security-Policy of the active theme package,
	// nil while a theme built into GoPress is active.
	themeCSP atomic.Pointer[themeCSP]
	// packageUpdateSlugs are the theme packages registered for update
	// checks (theme_package_updates.go).
	packageUpdateMu    sync.Mutex
	packageUpdateSlugs map[string]bool

	// Admin is created after repositories and the registry are ready.
	Admin *admin.Handler

	// HTTP runtime. Router can be rebuilt when theme/plugin state changes.
	Router *gin.Engine
	server *http.Server

	// apiLimiter is created once and reused across router rebuilds so the REST
	// rate budget survives theme switches and its cleanup goroutine is not leaked.
	apiLimiter *api.RateLimiter

	// Readiness: ready flips once BuildAndBootstrap has assembled the runtime;
	// shuttingDown flips as soon as shutdown begins so load balancers stop
	// routing new traffic before connections are drained.
	ready        atomic.Bool
	shuttingDown atomic.Bool
	shutdownOnce sync.Once
	shutdownErr  error

	// Background online migrations: migrationCtx is cancelled at shutdown,
	// which then waits for onlineMigrations.
	migrationCtx     context.Context
	migrationCancel  context.CancelFunc
	onlineMigrations sync.WaitGroup

	// OnRouterRebuild is called after the router is rebuilt, for example after a
	// theme switch. cmd/server uses it to swap the active HTTP handler without
	// restarting the process.
	OnRouterRebuild func(http.Handler)
}

// SitePublicPath returns a path below the active site's public directory.
//
// Use this for site-scoped generated files such as sitemap.xml, robots.txt,
// llms.txt, or similar public artifacts. The directory is derived from the
// active config path so multiple sites can share one application root safely.
func (e *Engine) SitePublicPath(parts ...string) string {
	elems := append([]string{e.SiteDir, "public"}, parts...)
	return filepath.Join(elems...)
}

// New creates a new Engine with the given config and database.
//
// New constructs in-memory services and repositories but does not load themes,
// plugins, options, menus, redirects, or routes. Callers should follow the
// boot sequence in BuildAndBootstrap or explicitly call Migrate, Bootstrap,
// LoadAllThemes, LoadAllPlugins, ReconcileActiveThemeDependencies, SetupAdmin,
// SetupRouter, and MarkReady in the same order.
func New(cfg *config.Config, db *gorm.DB) *Engine {
	// --- Cache: detect available backends, degrade gracefully ---
	var l1 cache.Cache
	var l2 cache.Cache

	// L1: always use in-process memory cache (10k entries)
	l1 = cache.NewMemoryCache(10000)
	logger.Info("Cache L1 (memory) enabled", "max_entries", 10000)

	// L2: try connecting to Redis if configured
	if cfg.Redis.Host != "" {
		addr := fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port)
		namespace := cfg.CacheNamespace()
		rc := cache.NewNamespacedRedisCache(addr, cfg.Redis.Password, cfg.Redis.DB, namespace)
		if rc != nil {
			l2 = rc
			logger.Info("Cache L2 (Redis) enabled", "addr", addr, "namespace", namespace)
		} else {
			logger.Info("Cache L2 (Redis) unavailable — running without distributed cache", "addr", addr)
		}
	} else {
		logger.Info("Cache L2 (Redis) not configured — running without distributed cache")
	}

	cacheMgr := cache.NewManager(l1, l2)

	// --- Worker pool ---
	wp := worker.NewPool(4)
	sched := worker.NewScheduler(wp)

	hookBus := hook.New()

	e := &Engine{
		Config: cfg,
		DB:     db,

		Hooks:      hookBus,
		Registry:   content.NewRegistry(),
		Shortcodes: newShortcodeRegistry(),
		Widgets:    widget.NewRegistry(),
		Options:    option.NewStore(db),
		Menus:      menu.NewStore(db, hookBus),
		RBAC:       user.NewRBAC(),
		Cache:      cacheMgr,
		Workers:    wp,
		Sched:      sched,

		Mail:  coreMail.NewService(cfg.Mail, hookBus),
		Audit: audit.NewService(db),

		Content:      content.NewRepositoryWithHooks(db, hookBus),
		Taxonomy:     taxonomy.NewRepository(db),
		Users:        user.NewRepository(db),
		Identities:   user.NewIdentityRepository(db),
		UserSessions: user.NewSessionRepository(db),
		Media:        media.NewRepository(db),

		themes:        make(map[string]coreTheme.Theme),
		PluginManager: plugin.NewManager(),
	}
	e.migrationCtx, e.migrationCancel = context.WithCancel(context.Background())
	e.PluginManager.SetBeforeActivate(e.migratePlugin)
	updateRegistry := updatecheck.NewRegistry()
	e.Updates = updatecheck.NewService(
		e.Options,
		updateRegistry,
		updatecheck.NewClient("GoPress/"+version.String()),
	)
	if err := updateRegistry.Register(updatecheck.Target{
		Kind:               updatecheck.KindCore,
		Slug:               "gopress",
		CurrentVersion:     version.String(),
		Channel:            "beta",
		Endpoint:           updatecheck.DefaultCoreEndpoint,
		ReportInstallation: true,
	}); err != nil {
		logger.Error("Failed to register core update target", "error", err)
	}
	e.Comments = comment.NewService(db, hookBus, e.Registry)
	e.ContentCommands = content.NewCommandService(db, e.Registry)
	e.TaxonomyCommands = taxonomy.NewCommandService(db, e.Registry)
	e.ContentCommands.SetMutationObserver(func(ctx context.Context, mutation content.Mutation) {
		switch mutation.Kind {
		case content.MutationCreated:
			e.Hooks.DoAction(ctx, hook.ContentCreated, mutation.Item, mutation.Meta)
		case content.MutationUpdated:
			e.Hooks.DoAction(ctx, hook.ContentUpdated, mutation.Item, mutation.Meta)
		case content.MutationPublished:
			e.Hooks.DoAction(ctx, hook.ContentPublished, mutation.Item)
		case content.MutationTrashed:
			e.Hooks.DoAction(ctx, hook.ContentTrashed, mutation.Item)
		case content.MutationRestored:
			e.Hooks.DoAction(ctx, hook.ContentRestored, mutation.Item)
		}
		cache.InvalidatePageCache(e.Cache)
	})
	e.TaxonomyCommands.SetMutationObserver(func(ctx context.Context, mutation taxonomy.Mutation) {
		switch mutation.Kind {
		case taxonomy.MutationCreated:
			e.Hooks.DoAction(ctx, hook.TaxonomyCreated, mutation.Item)
		case taxonomy.MutationUpdated:
			e.Hooks.DoAction(ctx, hook.TaxonomyUpdated, mutation.Item)
		case taxonomy.MutationDeleted:
			e.Hooks.DoAction(ctx, hook.TaxonomyDeleted, mutation.Item)
		}
		cache.InvalidatePageCache(e.Cache)
	})
	e.Media.SetMetadataObserver(func(ctx context.Context, item *media.Media) {
		e.Hooks.DoAction(ctx, hook.MediaMetadataUpdated, item)
		cache.InvalidatePageCache(e.Cache)
	})
	e.PublicSubmissions = content.NewPublicSubmissionService(e.Content, e.Users, e.Registry, e.RBAC)
	e.AgentTools = coreAgent.NewRegistry()
	e.AgentPolicy = coreAgent.NewPolicy()
	e.AgentCredentials = coreAgent.NewCredentialService(db, e.RBAC)
	e.AgentIdempotency = coreAgent.NewIdempotencyStore(db)
	e.AgentAudit = coreAgent.NewAuditStore(db)
	e.AgentExec = coreAgent.NewExecutor(
		e.AgentTools,
		e.AgentCredentials,
		coreAgent.NewAuthorizer(e.RBAC),
		e.AgentIdempotency,
		e.AgentAudit,
	)
	e.AgentExec.SetRiskPolicy(e.AgentPolicy)
	if _, err := coreAgent.RegisterCoreReadTools(e.AgentTools, coreAgent.CoreToolServices{
		ContentRegistry: e.Registry, ContentRepo: e.Content,
		ContentCommands: e.ContentCommands,
		TaxonomyRepo:    e.Taxonomy, MediaRepo: e.Media, Options: e.Options,
		SiteName: cfg.Site.Name, SiteURL: cfg.Site.URL, SiteTimezone: cfg.Site.Timezone,
		CoreVersion: version.String(),
	}); err != nil {
		logger.Error("Failed to register core Agent tools", "error", err)
	}
	if _, err := coreAgent.RegisterCoreWriteTools(e.AgentTools, coreAgent.CoreToolServices{
		ContentRegistry: e.Registry, ContentRepo: e.Content, ContentCommands: e.ContentCommands,
		MediaRepo: e.Media,
	}); err != nil {
		logger.Error("Failed to register core Agent write tools", "error", err)
	}

	// URL / SEO (depends on Registry, created after it)
	e.Rewrite = rewrite.NewEngine(e.Registry)
	e.SEO = rewrite.NewSEOBuilder(cfg.Site.URL, cfg.Site.Name, e.Rewrite)
	e.Sitemap = rewrite.NewSitemapGenerator(cfg.Site.URL, e.Registry, e.Content, e.Rewrite)
	e.Sitemap.SetTaxonomyRepo(e.Taxonomy)

	// secureCookies is true for HTTPS sites so both admin and public session
	// cookies get the Secure attribute; local HTTP development stays functional.
	secureCookies := strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.Site.URL)), "https://")

	// Initialize auth
	e.Auth = user.NewAuth(cfg.CMS.JWTSecret, cfg.CMS.JWTExpireHours, e.Users)
	e.Auth.SetSecureCookies(secureCookies)
	if db != nil {
		second, err := mfa.New(db, cfg.CMS.JWTSecret)
		if err != nil {
			logger.Error("Two-step verification is unavailable", "error", err)
		} else {
			e.MFA = second
			e.Auth.SetSecondFactor(second)
			e.Auth.SetSecondFactorPolicy(admin.SecondFactorPolicy(e.Options))
		}
	}
	e.RegistrationPolicy = user.NewRegistrationPolicy(e.Options, e.RBAC)
	e.AuthProviders = user.NewProviderRegistry()
	e.IdentityBroker = user.NewIdentityBroker(e.DB, e.Users, e.Identities, e.RegistrationPolicy)
	sessionLifetime := time.Duration(cfg.CMS.JWTExpireHours) * time.Hour
	publicSessions := user.NewSessionManager(e.UserSessions, e.Users, sessionLifetime)
	e.FrontendAuth = user.NewPublicAuth(
		e.IdentityBroker,
		publicSessions,
		e.AuthProviders,
		e.RegistrationPolicy,
		secureCookies,
		func() string {
			if e.Options != nil {
				if name := strings.TrimSpace(e.Options.Get("site_name")); name != "" {
					return name
				}
			}
			return cfg.Site.Name
		},
	)

	// Comment visibility changes affect anonymous full-page caches. Pending
	// comments are private to their authors and do not require a public flush.
	e.Hooks.AddAction(hook.CommentStatusChanged, func(_ context.Context, args ...interface{}) {
		if len(args) < 3 {
			return
		}
		oldStatus, _ := args[1].(string)
		newStatus, _ := args[2].(string)
		if oldStatus == comment.StatusApproved || newStatus == comment.StatusApproved {
			cache.InvalidatePageCache(e.Cache)
		}
	}, 10)

	// Initialize core i18n
	e.I18n = coreI18n.NewManager(cfg.Site.Language)

	return e
}

// RegisterUpdateTarget exposes the generic update registry to independently
// versioned themes and plugins without coupling core to a concrete extension.
func (e *Engine) RegisterUpdateTarget(target updatecheck.Target) error {
	if e == nil || e.Updates == nil || e.Updates.Registry() == nil {
		return fmt.Errorf("update service is unavailable")
	}
	return e.Updates.Registry().Register(target)
}

// LoadAllThemes builds every registered theme and activates one.
//
// A theme whose factory fails (an error, a panic, or no theme) is skipped and
// recorded in ThemeLoadIssues; it does not stop the site (audit A21). Theme
// packages, previews and the current versions of installed packages, are
// built after the compiled-in themes (see loadInstalledThemePackages), and a
// package that fails is recorded the same way.
//
// The theme to activate is the active_theme option, else config site.theme.
// When that theme is missing or fails to activate, the next candidate is
// tried: site.theme, then every built theme in slug order. Using a fallback
// is logged as an error and reported by ThemeFallback, and active_theme is
// not rewritten, so the configured theme comes back once it loads again.
// LoadAllThemes fails only when no theme can be activated.
func (e *Engine) LoadAllThemes() error {
	built := make(map[string]coreTheme.Theme)
	issues := make(map[string]string)
	for slug, entry := range registeredThemeFactories() {
		t, err := buildTheme(slug, entry.factory, e, entry.source.Dir)
		if err != nil {
			issues[slug] = err.Error()
			logger.Error("Theme failed to load; it is not available", "slug", slug, "error", err)
			continue
		}
		built[slug] = t
		logger.Info("Theme registered", "theme", t.Name(), "slug", slug)
	}
	// Theme packages may not take the slug of a compiled-in theme, failed or
	// not (the package check rejects it), so they never replace one. A
	// preview package wins over an installed package of the same slug.
	previewIssues := make(map[string]string)
	preview := e.loadPreviewThemePackages(previewIssues)
	installedIssues := make(map[string]string)
	installed := e.loadInstalledThemePackages(context.Background(), installedIssues, preview)
	for slug, t := range installed {
		built[slug] = t
	}
	for slug, t := range preview {
		built[slug] = t
	}
	e.mu.Lock()
	next := make(map[string]coreTheme.Theme, len(e.themes)+len(built))
	for slug, t := range e.themes {
		next[slug] = t
	}
	for slug, t := range built {
		next[slug] = t
	}
	e.themes = next
	e.themeLoadIssues = issues
	e.previewLoadIssues = previewIssues
	e.installedLoadIssues = installedIssues
	e.mu.Unlock()
	issues = mergeLoadIssues(issues, previewIssues, installedIssues)
	if slugs := diskFallbackThemes(next); len(slugs) > 0 {
		logger.Info("Themes read their files from their directory on disk; embed them with BaseTheme.InitBaseFS so they can run outside the source tree",
			"themes", strings.Join(slugs, ","))
	}

	configured := ""
	if e.Config != nil {
		configured = e.Config.Site.Theme
	}
	requested := ""
	if e.Options != nil {
		requested = e.Options.Get("active_theme")
	}
	if requested == "" {
		requested = configured
	}
	candidates := []string{requested, configured}
	slugs := make([]string, 0, len(next))
	for slug := range next {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	candidates = append(candidates, slugs...)

	tried := make(map[string]bool, len(candidates))
	var failures []string
	requestedReason := "no theme is configured"
	for _, slug := range candidates {
		if slug == "" || tried[slug] {
			continue
		}
		tried[slug] = true
		err := e.activateTheme(slug)
		if err != nil && issues[slug] != "" {
			err = errors.New(issues[slug])
		}
		if err == nil {
			if slug != requested {
				fallback := &ThemeFallback{Requested: requested, Used: slug, Reason: requestedReason}
				e.mu.Lock()
				e.themeFallback = fallback
				e.mu.Unlock()
				logger.Error("Configured theme unavailable; using a fallback theme until it loads again",
					"requested", requested, "used", slug, "reason", requestedReason)
			}
			return nil
		}
		if slug == requested {
			requestedReason = err.Error()
		}
		logger.Error("Theme could not be activated", "slug", slug, "error", err)
		failures = append(failures, fmt.Sprintf("%s: %v", slug, err))
	}
	if len(failures) == 0 {
		return errors.New("no theme could be activated: no themes are registered")
	}
	return fmt.Errorf("no theme could be activated: %s", strings.Join(failures, "; "))
}

// ThemeFallback reports a boot that used another theme because the
// configured one could not be activated, or nil.
func (e *Engine) ThemeFallback() *ThemeFallback {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.themeFallback == nil {
		return nil
	}
	copied := *e.themeFallback
	return &copied
}

// ThemeLoadIssues lists the compiled-in themes that failed to build and the
// theme packages that failed to load, sorted by slug. A package whose slug
// could not be read is listed under its path.
func (e *Engine) ThemeLoadIssues() []ThemeLoadIssue {
	e.mu.RLock()
	merged := mergeLoadIssues(e.themeLoadIssues, e.previewLoadIssues, e.installedLoadIssues)
	e.mu.RUnlock()
	out := make([]ThemeLoadIssue, 0, len(merged))
	for slug, reason := range merged {
		out = append(out, ThemeLoadIssue{Slug: slug, Reason: reason})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// mergeLoadIssues joins issue maps into a new one; reasons for the same key
// are joined.
func mergeLoadIssues(sets ...map[string]string) map[string]string {
	out := make(map[string]string)
	for _, set := range sets {
		for key, reason := range set {
			if prev, ok := out[key]; ok {
				reason = prev + "; " + reason
			}
			out[key] = reason
		}
	}
	return out
}

// themeSnapshot returns the current theme set. The map must not be modified.
func (e *Engine) themeSnapshot() map[string]coreTheme.Theme {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.themes
}

// lookupTheme returns the usable theme with the given slug.
func (e *Engine) lookupTheme(slug string) (coreTheme.Theme, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	t, ok := e.themes[slug]
	return t, ok
}

// withTheme returns a copy of themes with slug set to t, or removed when t
// is nil.
func withTheme(themes map[string]coreTheme.Theme, slug string, t coreTheme.Theme) map[string]coreTheme.Theme {
	next := make(map[string]coreTheme.Theme, len(themes)+1)
	for k, v := range themes {
		next[k] = v
	}
	if t == nil {
		delete(next, slug)
	} else {
		next[slug] = t
	}
	return next
}

// checkRuntimeThemeSlug rejects slugs a theme added at runtime cannot use:
// invalid ones and those of themes or plugins compiled into the binary.
func checkRuntimeThemeSlug(slug string) error {
	if !plugin.ValidSlug(slug) {
		return fmt.Errorf("invalid theme slug %q", slug)
	}
	if compiledExtension(slug) {
		return fmt.Errorf("%q is the name of a theme or plugin built into GoPress", slug)
	}
	return nil
}

// AddTheme makes a theme available without a restart, for example an
// installed theme package. The slug must be valid, must not belong to a theme
// or plugin compiled into the binary, and must not be loaded already (use
// ReplaceTheme to upgrade). Activating it is a separate SwitchTheme.
func (e *Engine) AddTheme(slug string, t coreTheme.Theme) error {
	if err := checkRuntimeThemeSlug(slug); err != nil {
		return err
	}
	if t == nil {
		return fmt.Errorf("theme %q is nil", slug)
	}
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, exists := e.themes[slug]; exists {
		return fmt.Errorf("theme %q is already loaded", slug)
	}
	e.themes = withTheme(e.themes, slug, t)
	logger.Info("Theme added", "theme", t.Name(), "slug", slug)
	return nil
}

// ReplaceTheme swaps a theme added at runtime for a new instance, for an
// upgrade or rollback. When the theme is active, the new instance is
// activated first and replaces the old one only if activation succeeds;
// otherwise the old instance stays active and the error is returned.
func (e *Engine) ReplaceTheme(slug string, t coreTheme.Theme) error {
	if err := checkRuntimeThemeSlug(slug); err != nil {
		return err
	}
	if t == nil {
		return fmt.Errorf("theme %q is nil", slug)
	}
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if _, ok := e.lookupTheme(slug); !ok {
		return fmt.Errorf("theme %q is not loaded", slug)
	}
	if e.ActiveThemeName() == slug {
		if err := e.activateThemeInstance(slug, t, true); err != nil {
			return err
		}
		e.flushThemeCaches()
		if e.Router != nil {
			e.rebuildRouter()
		}
		logger.Info("Active theme replaced", "theme", t.Name(), "slug", slug)
		return nil
	}
	e.mu.Lock()
	e.themes = withTheme(e.themes, slug, t)
	e.mu.Unlock()
	logger.Info("Theme replaced", "theme", t.Name(), "slug", slug)
	return nil
}

// RemoveTheme removes a theme added at runtime. The active theme cannot be
// removed; switch to another theme first.
func (e *Engine) RemoveTheme(slug string) error {
	if err := checkRuntimeThemeSlug(slug); err != nil {
		return err
	}
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.themes[slug]; !ok {
		return fmt.Errorf("theme %q is not loaded", slug)
	}
	if e.activeThemeName == slug {
		return fmt.Errorf("theme %q is active; switch to another theme before removing it", slug)
	}
	e.themes = withTheme(e.themes, slug, nil)
	logger.Info("Theme removed", "slug", slug)
	return nil
}

// activateTheme activates a theme by slug without persisting the choice.
//
// Activation builds the theme's runtime state first and only then swaps it in
// (audit A02), so concurrent requests never see an empty or half-built state
// and a failure leaves the previous theme fully in place:
//
//  1. Build: a fresh content registry with core types, the theme's theme.toml
//     types, and plugin types from the content.register_types hook (which
//     receives the new registry); staged menu locations and translatable
//     option keys, filled by theme.toml and Theme.Setup; the public submission
//     capabilities the new registry asks for; and the theme's locale layer.
//     A theme config error or a panic in Setup discards everything staged.
//  2. Commit, without I/O: registry, menu locations, translatable keys, RBAC
//     grants (only the difference), locales, and finally the active theme.
//
// Callers serialize activations (lifecycleMu, or the single-threaded boot).
func (e *Engine) activateTheme(name string) error {
	theme, ok := e.lookupTheme(name)
	if !ok {
		return fmt.Errorf("theme %q not found in registered themes", name)
	}
	return e.activateThemeInstance(name, theme, false)
}

// activateThemeInstance activates theme under name. With publish, the
// instance also replaces the theme set's entry for name in the same commit,
// so requests never see the new instance with the old runtime state (used
// to replace the active theme).
func (e *Engine) activateThemeInstance(name string, theme coreTheme.Theme, publish bool) (err error) {
	themeFS := e.themeFSFor(name, theme)
	themeConfig, err := e.themeFileConfig(name, theme)
	if err != nil {
		return fmt.Errorf("failed to load theme config for %q: %w", name, err)
	}
	// An invalid [[settings]] declaration fails the activation before any
	// state is staged, so the current theme stays in place.
	settings, err := themeConfig.SettingsSchema()
	if err != nil {
		return fmt.Errorf("invalid settings declaration in theme %q: %w", name, err)
	}

	// 1. Build.
	next := content.NewRegistry()
	registerCoreTypes(next)
	coreTheme.RegisterContentTypesFromConfig(next, themeConfig)

	if e.Menus != nil {
		e.Menus.StageLocations()
	}
	option.StageThemeTranslatables()
	committed := false
	defer func() {
		if committed {
			return
		}
		if e.Menus != nil {
			e.Menus.DiscardLocations()
		}
		option.DiscardThemeTranslatables()
	}()

	if e.Menus != nil {
		coreTheme.RegisterMenuLocationsFromConfig(e.Menus, themeConfig)
	}
	// Declared translatable settings join the staged set before Setup, so a
	// theme that still registers some of them in Go does not duplicate them.
	coreTheme.RegisterTranslatableSettings(settings)
	// Active plugins contribute content types that must survive theme switches.
	// They register them into the hook argument, which is the new registry.
	if e.Hooks != nil {
		e.Hooks.DoAction(context.Background(), hook.ContentRegisterTypes, next)
	}
	wantGrants := publicSubmissionCapabilities(next)
	if err := setupTheme(theme, e); err != nil {
		return err
	}
	var locales coreI18n.ThemeLocales
	if e.I18n != nil {
		locales = e.I18n.PrepareThemeLocales(themeFS)
	}

	// 2. Commit.
	e.Registry.ReplaceWith(next)
	if e.Menus != nil {
		e.Menus.CommitLocations()
	}
	option.CommitThemeTranslatables()
	if e.RBAC != nil {
		e.themeSubmissionGrants = e.RBAC.ReplaceGrants(e.themeSubmissionGrants, wantGrants)
	}
	if e.I18n != nil {
		e.I18n.SetThemeLocales(locales)
	}
	e.mu.Lock()
	if publish {
		e.themes = withTheme(e.themes, name, theme)
	}
	e.activeThemeName = name
	e.mu.Unlock()
	e.setThemeCSP(theme)
	committed = true

	logger.Info("Theme activated", "theme", theme.Name(), "slug", name)
	return nil
}

// setupTheme runs Theme.Setup and turns a panic into an error, so a broken
// theme cannot leave a switch half done.
func setupTheme(theme coreTheme.Theme, app coreTheme.App) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("theme %q setup panicked: %v", theme.Name(), r)
		}
	}()
	theme.Setup(app)
	return nil
}

// publicSubmissionCapabilities lists the RBAC capabilities that registry's
// declarative public submission policies ask for.
func publicSubmissionCapabilities(registry *content.Registry) []user.CapabilityRef {
	if registry == nil {
		return nil
	}
	var refs []user.CapabilityRef
	for _, def := range registry.AllTypes() {
		if def == nil || !def.PublicSubmission.Enabled {
			continue
		}
		for _, role := range def.PublicSubmission.Roles {
			refs = append(refs,
				user.CapabilityRef{Role: role, Resource: def.Name, Action: "create"},
				user.CapabilityRef{Role: role, Resource: def.Name, Action: "read_own"},
			)
			if def.PublicSubmission.AllowUpdateOwn {
				refs = append(refs, user.CapabilityRef{Role: role, Resource: def.Name, Action: "update_own"})
			}
			if def.PublicSubmission.AllowDeleteOwn {
				refs = append(refs, user.CapabilityRef{Role: role, Resource: def.Name, Action: "delete_own"})
			}
		}
	}
	return refs
}

// registerPublicSubmissionCapabilities converts declarative content-type
// policies of the current registry into ordinary RBAC capabilities for the
// duration of the active theme, replacing the previous theme's grants.
func (e *Engine) registerPublicSubmissionCapabilities() {
	if e == nil || e.RBAC == nil || e.Registry == nil {
		return
	}
	e.themeSubmissionGrants = e.RBAC.ReplaceGrants(e.themeSubmissionGrants, publicSubmissionCapabilities(e.Registry))
}

// revokePublicSubmissionCapabilities removes the active theme's grants,
// keeping capabilities the roles had before.
func (e *Engine) revokePublicSubmissionCapabilities() {
	if e == nil || e.RBAC == nil {
		return
	}
	e.themeSubmissionGrants = e.RBAC.ReplaceGrants(e.themeSubmissionGrants, nil)
}

// RefreshActiveTheme re-activates the current theme (rebuilding the content
// registry from core + active-theme + plugin-contributed types via the
// content.register_types hook) and rebuilds the router. Call it after a plugin
// is toggled so its content types, admin nav, and routes appear or disappear
// cleanly without a process restart.
func (e *Engine) RefreshActiveTheme() error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	return e.refreshActiveThemeLocked()
}

// refreshActiveThemeLocked is RefreshActiveTheme for callers that already hold
// lifecycleMu.
func (e *Engine) refreshActiveThemeLocked() error {
	name := e.ActiveThemeName()
	if name == "" {
		return nil
	}
	if err := e.activateTheme(name); err != nil {
		return err
	}
	e.rebuildRouter()
	return nil
}

// registerCoreTypes registers content types and taxonomies that are part of
// GoPress core and must survive theme switches.
//
// Theme activation builds each new registry from these definitions first, so
// anything listed here is treated as framework-level surface area rather than
// a theme-specific model.
func registerCoreTypes(registry *content.Registry) {
	// page: root-level standalone pages (about, terms, privacy). A core type on
	// the unified Content model — hierarchical, rootless permalinks (/about), no
	// public archive, fully authorable in admin. Rendered through the active
	// theme's base layout so nav/footer/styling are shared automatically.
	registry.RegisterType(content.ContentTypeDef{
		Name:         "page",
		Label:        "页面",
		LabelPlural:  "页面",
		HasArchive:   false,
		Hierarchical: true,
		Supports:     []string{"title", "content", "excerpt", "thumbnail"},
		Taxonomies:   []string{"category"},
		Rewrite:      content.RewriteRule{Rootless: true},
		MenuIcon:     "page",
		MenuOrder:    20,
	})

	registry.RegisterType(content.ContentTypeDef{
		Name:        "post",
		Label:       "文章",
		LabelPlural: "文章列表",
		HasArchive:  true,
		Supports:    []string{"title", "content", "excerpt", "thumbnail", "publish_date", "comments"},
		Taxonomies:  []string{"category", "tag"},
		Rewrite:     content.RewriteRule{Slug: "blog"},
		MenuOrder:   100,
	})

	registry.RegisterType(content.ContentTypeDef{
		Name:        "contact_message",
		Label:       "联系留言",
		LabelPlural: "联系留言",
		HasArchive:  false,
		ReadOnly:    true,
		MetaFields: []content.MetaFieldDef{
			{Key: "email", Label: "邮箱", Type: "string"},
			{Key: "phone", Label: "电话", Type: "string"},
		},
		MenuOrder: 110,
	})

	registry.RegisterTaxonomy(content.TaxonomyDef{
		Name:         "category",
		Label:        "分类",
		LabelPlural:  "分类列表",
		ContentTypes: []string{"post", "page"},
		Hierarchical: true,
	})

	registry.RegisterTaxonomy(content.TaxonomyDef{
		Name:         "tag",
		Label:        "标签",
		LabelPlural:  "标签列表",
		ContentTypes: []string{"post"},
		Hierarchical: false,
	})
}

// SwitchTheme switches the active theme and persists the choice to the options table.
//
// The change takes effect immediately: the registry is rebuilt, page and
// fragment caches are flushed, the Gin router is rebuilt so dynamic admin routes
// match the new registry, and future front-end requests are dispatched to the
// new active theme. If the new theme cannot be activated or recorded, the
// previous theme and any auto-activated dependencies are restored so the running
// process and the next boot agree.
func (e *Engine) SwitchTheme(name string) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()

	// An installed theme package must still be installed, sound, and not
	// revoked by the market.
	if err := e.checkThemePackageSwitch(name); err != nil {
		return fmt.Errorf("cannot switch to theme %q: %w", name, err)
	}
	// Pre-flight the target theme's declared dependencies. Missing/incompatible
	// (non-optional) plugins or an unmet core constraint block the switch.
	report := e.ThemeDependencies(name)
	if err := report.BlockingError(); err != nil {
		return fmt.Errorf("cannot switch to theme %q: %w", name, err)
	}
	previous := e.ActiveThemeName()
	// Auto-activate present-but-inactive required plugins first so the new theme
	// works immediately. Roll them back if theme activation then fails.
	activated := e.ActivateThemeDependencies(report)

	if err := e.activateTheme(name); err != nil {
		e.restoreThemeLocked(previous, name, activated)
		return err
	}
	if err := e.Options.Set("active_theme", name); err != nil {
		e.restoreThemeLocked(previous, name, activated)
		return fmt.Errorf("failed to persist active theme %q: %w", name, err)
	}
	// The administrator chose a theme, so any boot fallback is over.
	e.mu.Lock()
	e.themeFallback = nil
	e.mu.Unlock()
	e.flushThemeCaches()
	logger.Info("Caches flushed after theme switch", "theme", name)

	// Rebuild router so dynamic admin routes reflect the new registry.
	e.rebuildRouter()
	return nil
}

// restoreThemeLocked undoes a failed SwitchTheme: it stops dependencies that
// were auto-activated for the target theme and re-activates the previous theme,
// whose registry may already have been cleared by the failed attempt.
func (e *Engine) restoreThemeLocked(previous, failed string, activated []string) {
	for _, pn := range activated {
		e.PluginManager.Deactivate(pn, e)
		if e.Options != nil {
			if err := e.Options.Set("plugin_active_"+pn, "false"); err != nil {
				logger.Error("Failed to persist dependency rollback", "plugin", pn, "error", err)
			}
		}
	}
	if previous != "" && previous != failed {
		if err := e.activateTheme(previous); err != nil {
			logger.Error("Failed to restore previous theme", "theme", previous, "error", err)
		}
	}
	e.flushThemeCaches()
	e.rebuildRouter()
}

// flushThemeCaches drops rendered page and fragment caches after the active
// presentation changes.
func (e *Engine) flushThemeCaches() {
	if e.Cache == nil {
		return
	}
	e.Cache.DeleteByPrefix("page:")
	e.Cache.DeleteByPrefix("frag:")
}

// ActiveTheme returns the currently active theme instance.
func (e *Engine) ActiveTheme() coreTheme.Theme {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.themes[e.activeThemeName]
}

// ActiveThemeName returns the slug of the currently active theme.
func (e *Engine) ActiveThemeName() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.activeThemeName
}

// AvailableThemes returns info about all registered themes.
func (e *Engine) AvailableThemes() []ThemeInfo {
	active := e.ActiveThemeName()
	themes := e.themeSnapshot()
	infos := make([]ThemeInfo, 0, len(themes))
	for slug, t := range themes {
		infos = append(infos, ThemeInfo{
			Name:        t.Name(),
			Slug:        slug,
			Version:     t.Version(),
			Description: t.Description(),
			Author:      t.Author(),
			Active:      slug == active,
			LogoSVG:     extensionLogoSVG(t),
		})
	}
	return infos
}

// ValidateExtensionVersions returns human-readable problems for every loaded
// theme or plugin whose declared version is not valid semver. Dependency
// constraints can only be evaluated against valid semver, so this is the gate
// that keeps versions machine-comparable. It is non-fatal by design: callers
// (boot) log the warnings and keep running; the CLI can treat them as errors.
func (e *Engine) ValidateExtensionVersions() []string {
	var problems []string
	for slug, t := range e.themeSnapshot() {
		if !semver.Valid(t.Version()) {
			problems = append(problems, fmt.Sprintf("theme %q has invalid semver version %q", slug, t.Version()))
		}
	}
	for _, p := range e.PluginManager.RegisteredPlugins() {
		if !semver.Valid(p.Version()) {
			problems = append(problems, fmt.Sprintf("plugin %q has invalid semver version %q", p.Name(), p.Version()))
		}
	}
	return problems
}

// extensionLogoSVG extracts and sanitizes the inline SVG logo from a theme or
// plugin that implements LogoSVG() string (theme.LogoProvider / plugin.LogoProvider).
// Returns "" when the extension provides no logo. The result is sanitized so it
// is safe to inline into admin pages, even for third-party extensions.
func extensionLogoSVG(x interface{}) string {
	lp, ok := x.(interface{ LogoSVG() string })
	if !ok {
		return ""
	}
	return content.SanitizeSVG(lp.LogoSVG())
}

// ThemeDemoSeedPath returns the seed.toml path for the given theme slug,
// or "" if the theme does not provide demo data.
//
// Deprecated: it only reports DemoDataProvider paths and returns "" for themes
// whose files come from an asset filesystem. Use HasThemeDemoData.
func (e *Engine) ThemeDemoSeedPath(slug string) string {
	t, ok := e.lookupTheme(slug)
	if !ok {
		return ""
	}
	if dp, ok := t.(coreTheme.DemoDataProvider); ok {
		return dp.DemoSeedPath()
	}
	return ""
}

// IsThemeDemoImported checks the option store for a per-theme flag.
func (e *Engine) IsThemeDemoImported(slug string) bool {
	return e.Options.Get("demo_imported_"+slug) == "1"
}

// ThemeSettingsTemplatePath returns the admin settings template path for
// the given theme slug, or "" if the theme does not provide a settings page.
//
// Deprecated: it only reports SettingsProvider paths and returns "" for themes
// whose files come from an asset filesystem. Use ThemeSettingsTemplate.
func (e *Engine) ThemeSettingsTemplatePath(slug string) string {
	t, ok := e.lookupTheme(slug)
	if !ok {
		return ""
	}
	if sp, ok := t.(coreTheme.SettingsProvider); ok {
		return sp.SettingsTemplatePath()
	}
	return ""
}

// ActiveThemePageTemplates returns the active theme's declared selectable page
// templates ([[page_templates]] in theme.toml), used by the admin page editor's
// template dropdown. Returns nil when the theme declares none.
func (e *Engine) ActiveThemePageTemplates() []coreTheme.PageTemplateConfig {
	if t := e.ActiveTheme(); t != nil {
		if fp, ok := t.(coreTheme.FileConfigProvider); ok {
			if cfg := fp.FileConfig(); cfg != nil {
				return cfg.PageTemplates
			}
		}
	}
	return nil
}

// ActiveThemeWidgetAreas returns the widget areas the active theme declares
// ([[widget_areas]] in theme.toml). Returns nil when the theme declares none.
func (e *Engine) ActiveThemeWidgetAreas() []coreTheme.WidgetAreaConfig {
	if t := e.ActiveTheme(); t != nil {
		if fp, ok := t.(coreTheme.FileConfigProvider); ok {
			if cfg := fp.FileConfig(); cfg != nil {
				return cfg.WidgetAreas
			}
		}
	}
	return nil
}

// ImportThemeDemoData seeds demo data for the specified theme.
//
// The seed operation intentionally replaces existing demo-managed content. It
// then marks the theme as imported, reloads options so seeded settings become
// visible immediately, and flushes caches so the next request renders from the
// fresh database state.
//
// Demo data of a theme package is untrusted and restricted; see
// packageSeedPolicy.
func (e *Engine) ImportThemeDemoData(slug string) error {
	seed, ok := e.themeDemoSeed(slug)
	if !ok {
		return fmt.Errorf("theme %q does not provide demo data", slug)
	}
	var policy *packageSeedPolicy
	if t, ok := e.lookupTheme(slug); ok {
		if _, isPackage := coreTheme.PackageInfoOf(t); isPackage {
			p, err := e.packageSeedPolicyFor(slug, t)
			if err != nil {
				return err
			}
			policy = p
		}
	}
	if err := e.forceSeedFS(seed.FS, seed.Name, policy); err != nil {
		return err
	}
	// Mark as imported so the UI disables the button
	_ = e.Options.Set("demo_imported_"+slug, "1")
	// Reload options into memory so settings from seed take effect
	e.Options.LoadAll()
	// Flush all caches so pages render fresh content
	e.Cache.Flush()
	logger.Info("Caches flushed after demo data import", "theme", slug)
	return nil
}

// LoadPlugin registers a plugin and activates it unless a persisted
// "plugin_active_<name> = false" option marks it as intentionally disabled.
// Missing option is treated as "active" to preserve first-run behavior.
func (e *Engine) LoadPlugin(p plugin.Plugin) {
	e.PluginManager.Register(p)
	persisted := ""
	if e.Options != nil {
		persisted = e.Options.Get("plugin_active_" + p.Name())
	}
	switch {
	case persisted == "false":
		logger.Info("Plugin registered but inactive (persisted state)",
			"plugin", p.Name(), "version", p.Version())
		return
	case persisted == "" && pluginDefaultInactive(p):
		// Opt-in module (e.g. commerce): off until the operator enables it.
		logger.Info("Plugin registered but inactive by default (opt-in module)",
			"plugin", p.Name(), "version", p.Version())
		return
	}
	if err := e.PluginManager.TryActivate(p.Name(), e); err != nil {
		logger.Error("Plugin not activated", "plugin", p.Name(), "version", p.Version(), "error", err)
		return
	}
	logger.Info("Plugin activated", "plugin", p.Name(), "version", p.Version())
}

// pluginDefaultInactive reports whether a plugin declares itself off by default.
func pluginDefaultInactive(p plugin.Plugin) bool {
	if dp, ok := p.(plugin.DefaultInactiveProvider); ok {
		return dp.DefaultInactive()
	}
	return false
}

// LoadAllPlugins loads all auto-registered plugins (those registered via init() + RegisterPlugin).
func (e *Engine) LoadAllPlugins() {
	factories := AllPluginFactories()
	// Deterministic load order (the factory registry is a map). Activation order
	// being stable matters once dependencies are involved and makes boot reproducible.
	names := make([]string, 0, len(factories))
	for name := range factories {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		logger.Info("Loading plugin", "name", name)
		factories[name](e)
	}
	if slugs := diskFallbackPlugins(e.PluginManager.RegisteredPlugins()); len(slugs) > 0 {
		logger.Info("Plugins read their files from plugins/<slug> on disk; implement plugin.AssetsProvider so they can run outside the source tree",
			"plugins", strings.Join(slugs, ","))
	}
}

// Bootstrap loads persisted runtime state after migrations and before themes,
// plugins, and admin are loaded.
//
// It refreshes memory-backed stores, creates the redirect manager, starts
// scheduled jobs, and fires the engine init hook. It does not build the router;
// SetupRouter is separate so callers can load plugins before final route
// registration.
func (e *Engine) Bootstrap() error {
	// 1. Load global options into memory
	e.Options.LoadAll()

	// 2. Load menus into memory
	e.Menus.LoadAll()

	// 3. Initialize redirect manager (auto-migrates table)
	e.Redirects = rewrite.NewRedirectManager(e.DB)
	if err := e.Redirects.Migrate(); err != nil {
		logger.Error("Failed to migrate redirects table", "error", err)
	}

	// 4. Register scheduled jobs
	e.Sched.AddJob("cache-cleanup", 10*time.Minute, func(ctx context.Context) error {
		// Periodic expired-entry eviction is handled by MemoryCache internally;
		// this job is a hook point for future cache warming or stats collection.
		logger.Info("Scheduled cache maintenance completed")
		return nil
	})
	e.Sched.AddJob("expired-public-sessions", time.Hour, func(ctx context.Context) error {
		return e.UserSessions.DeleteExpired(ctx, time.Now().UTC())
	})
	if e.Updates != nil {
		e.Updates.Prepare()
		e.Sched.AddJob("update-check", 5*time.Minute, e.Updates.RunDue)
	}
	e.Sched.Start()

	// 5. Fire init hook
	notification.NewContactMessageNotifier(e.Hooks, e.Options, e.Mail, e.Workers, e.Config.Site.Name, e.Config.Site.URL).Register()
	e.Hooks.DoAction(context.Background(), "engine.init")

	logger.Info("GoPress engine bootstrapped")
	return nil
}

// SetupRouter creates the Gin router with a front-controller dispatcher.
//
// Theme routes are not registered directly on Gin. Instead, a catch-all NoRoute
// handler delegates front-end requests to the active theme at runtime. This is
// what makes theme switching possible without restarting the process.
func (e *Engine) SetupRouter() *gin.Engine {
	if e.Config.Server.Mode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.Default()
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

	// Core i18n middleware (sets default localizer; multilang plugin may override via middleware.early)
	if e.I18n != nil {
		r.Use(e.I18n.Middleware())
	}

	// Page cache middleware (only effective when cache is available)
	// Fire early middleware hook (runs BEFORE page cache — for plugins like multilang)
	e.Hooks.DoAction(context.Background(), "middleware.early", r)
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

	// robots.txt
	serveRobots := func(c *gin.Context) {
		c.Header("Content-Type", "text/plain")
		c.String(http.StatusOK, "User-agent: *\nAllow: /\nSitemap: %s/sitemap.xml\n", e.Config.Site.URL)
	}
	r.GET("/robots.txt", serveRobots)
	r.HEAD("/robots.txt", serveRobots)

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

// rebuildRouter reapplies every active extension's middleware and route hooks,
// then publishes the replacement handler to the running server.
func (e *Engine) rebuildRouter() {
	e.SetupRouter()
	if e.OnRouterRebuild != nil {
		e.OnRouterRebuild(e.Router)
	}
}

// serveStatic handles all /static/* requests.
// Routes to admin assets, core's front-end assets, uploads, or active theme
// static files.
func (e *Engine) serveStatic(c *gin.Context) {
	fp := c.Param("filepath") // e.g. "/admin/css/admin.css" or "/css/style.css"

	// Browsers resolve ".." before sending a request, so a path that still
	// has such a segment names no asset. Refuse it before any lookup: the
	// disk lookups below would otherwise answer for files outside their
	// directory (os.Stat succeeds, then http.ServeFile refuses with 400),
	// telling a prober which files exist on the server.
	if hasDotDotSegment(fp) {
		serveStaticNotFound(c)
		return
	}

	// Admin static assets
	if strings.HasPrefix(fp, "/admin/") {
		e.serveStaticFile(c, filepath.Join("core/admin/static", strings.TrimPrefix(fp, "/admin/")), c.Query("v") != "")
		return
	}

	// Core front-end assets. The directory is reserved: a missing file is a
	// 404, never the theme's file of the same name.
	if name, ok := strings.CutPrefix(fp, "/"+frontend.Dir+"/"); ok {
		serveFrontendAsset(c, name)
		return
	}

	// User uploads — serve from config upload directory
	if strings.HasPrefix(fp, "/uploads/") {
		relPath := strings.TrimPrefix(fp, "/uploads/")
		applyActiveMarkupGuards(c, relPath)
		e.serveStaticFile(c, filepath.Join(e.Config.CMS.UploadDir, relPath), true)
		return
	}

	// Theme static assets — serve from the active theme's static files
	theme := e.ActiveTheme()
	if theme != nil {
		name := strings.TrimPrefix(fp, "/")
		// A theme package's files come from a third party: give them the
		// same guards as uploads, a second line behind the package check.
		if _, isPackage := coreTheme.PackageInfoOf(theme); isPackage {
			applyActiveMarkupGuards(c, name)
		}
		serveStaticFS(c, coreTheme.StaticFS(theme), name, c.Query("v") != "")
		return
	}

	serveStaticNotFound(c)
}

// hasDotDotSegment reports whether a URL path has a ".." segment, with
// either slash as the separator (backslash separates paths on Windows).
func hasDotDotSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// serveFrontendAsset serves one of core's embedded front-end assets.
func serveFrontendAsset(c *gin.Context, name string) {
	ctype, ok := frontend.ContentType(name)
	if !ok {
		serveStaticNotFound(c)
		return
	}
	c.Header("Content-Type", ctype)
	c.Header("X-Content-Type-Options", "nosniff")
	serveStaticFS(c, frontend.FS(), name, c.Query("v") != "")
}

// activeMarkupExtensions lists extensions a browser may render as an
// executable document (scripts, event handlers). Untrusted files with these
// extensions, uploads and theme package files, are a stored-XSS vector when
// served inline from the site origin, so responses for them are forced to
// download and sandboxed.
var activeMarkupExtensions = map[string]bool{
	".svg": true, ".svgz": true, ".html": true, ".htm": true,
	".xhtml": true, ".xht": true, ".xml": true, ".mhtml": true,
}

// applyActiveMarkupGuards hardens responses for untrusted files: uploads and
// theme package static files. Only script-capable markup is affected: it is
// served with Content-Disposition: attachment plus a locked-down CSP so
// navigating directly to it cannot run JavaScript in the site origin.
// Ordinary image embeds via <img> ignore Content-Disposition, so existing
// media (including inline SVG logos) keeps rendering while the XSS vector is
// closed.
func applyActiveMarkupGuards(c *gin.Context, relPath string) {
	if activeMarkupExtensions[strings.ToLower(filepath.Ext(relPath))] {
		c.Header("Content-Disposition", "attachment")
		c.Header("Content-Security-Policy", "sandbox; default-src 'none'")
		c.Header("X-Content-Type-Options", "nosniff")
	}
}

func (e *Engine) serveStaticFile(c *gin.Context, filePath string, immutable bool) {
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() {
		serveStaticNotFound(c)
		return
	}
	setStaticCacheHeaders(c, immutable)
	c.File(filePath)
}

func serveStaticNotFound(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Expires", "0")
	c.String(http.StatusNotFound, "404 page not found")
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

// RequireSecondFactor protects a sensitive plugin route: the signed-in
// admin user must have two-step verification on and send a fresh code from
// their authenticator app with each request (form field otp_code or header
// X-GoPress-OTP). Place it after admin.RequirePermission. See
// admin.RequireSecondFactor for the responses.
func (e *Engine) RequireSecondFactor() gin.HandlerFunc {
	return admin.RequireSecondFactor(e.MFA, e.Audit)
}

// VerifySecondFactor checks the second-factor code of the current request
// for a plugin handler that answers with a page: "" when it is accepted,
// otherwise second_factor_not_enrolled, second_factor_invalid,
// second_factor_locked or second_factor_unavailable. See
// admin.VerifySecondFactor.
func (e *Engine) VerifySecondFactor(c *gin.Context) string {
	return admin.VerifySecondFactor(c, e.MFA, e.Audit)
}

// HasSecondFactor reports whether an admin user has two-step verification
// on, so a page can tell them before they try a sensitive action.
func (e *Engine) HasSecondFactor(userID uint) bool {
	if e == nil || e.MFA == nil {
		return false
	}
	_, on, err := e.MFA.EnabledAt(userID)
	return err == nil && on
}

// SetupAdmin creates the admin module and handler.
// Admin templates and static assets live under core/admin/templates and core/admin/static.
func (e *Engine) SetupAdmin() {
	svc := admin.NewService(
		e.DB,
		e.Content,
		e.Taxonomy,
		e.Users,
		e.Media,
		e.Options,
		e.Auth,
		e.RBAC,
		e.Config.Site.Name,
		e.Config.Site.Timezone,
		e.Config,
		e.ConfigPath,
		e.Mail,
		e.SitePublicPath(),
		e.Registry,
	)
	svc.SetCommentService(e.Comments)
	svc.SetAuditService(e.Audit)
	svc.SetMFA(e.MFA)
	svc.SetContentCommandService(e.ContentCommands)
	svc.SetTaxonomyCommandService(e.TaxonomyCommands)
	h := admin.NewHandler(svc, e.Registry, "core/admin/templates")
	h.SetUpdateStatusProvider(e.Updates)

	// Inject engine hook bus so handlers can invoke plugin-provided filters
	h.SetHookBus(e.Hooks)

	// Inject theme management callbacks
	h.SetThemeManager(&admin.ThemeManager{
		SwitchFn: e.SwitchTheme,
		ActiveFn: e.ActiveThemeName,
		AvailableFn: func() []admin.ThemeDisplayInfo {
			themes := e.AvailableThemes()
			packages := e.themePackageDisplays(e.themeSnapshot())
			result := make([]admin.ThemeDisplayInfo, len(themes))
			for i, t := range themes {
				di := admin.ThemeDisplayInfo{
					Name:         t.Name,
					Slug:         t.Slug,
					Version:      t.Version,
					Description:  t.Description,
					Author:       t.Author,
					Active:       t.Active,
					HasDemoData:  e.HasThemeDemoData(t.Slug),
					DemoImported: e.IsThemeDemoImported(t.Slug),
					HasSettings:  e.ThemeSettingsTemplate(t.Slug).Valid() || e.themeDeclaresSettings(t.Slug),
					LogoSVG:      template.HTML(t.LogoSVG),
				}
				// Dependency status for the card: blocked (can't switch) vs the
				// list of plugins that would be auto-activated on switch.
				rep := e.ThemeDependencies(t.Slug)
				if err := rep.BlockingError(); err != nil {
					di.DepBlocked = true
					di.DepReason = err.Error()
				}
				di.DepInactivePlugins = rep.InactiveDeps()
				di.DepInactiveSummary = strings.Join(di.DepInactivePlugins, ", ")
				if pkg, ok := packages[t.Slug]; ok {
					di.Package, di.PackageSource = true, pkg.Source
					di.Unsigned, di.Revoked = pkg.Unsigned, pkg.Revoked
					di.External, di.ExternalSummary = pkg.External, strings.Join(pkg.External, ", ")
					if update := e.ThemePackageUpdate(t.Slug); update != nil {
						di.UpdateVersion, di.UpdateSeverity = update.LatestVersion, update.Severity
					}
				}
				result[i] = di
			}
			return result
		},
		ImportDemoFn:       e.ImportThemeDemoData,
		SettingsTemplateFn: e.ThemeSettingsTemplate,
		SettingsSchemaFn:   e.ThemeSettingsSchema,
		FallbackFn: func() *admin.ThemeFallbackInfo {
			fallback := e.ThemeFallback()
			if fallback == nil {
				return nil
			}
			return &admin.ThemeFallbackInfo{Requested: fallback.Requested, Used: fallback.Used}
		},
		LoadIssuesFn: func() []admin.ThemeLoadIssueInfo {
			issues := e.ThemeLoadIssues()
			out := make([]admin.ThemeLoadIssueInfo, len(issues))
			for i, issue := range issues {
				out[i] = admin.ThemeLoadIssueInfo{Slug: issue.Slug, Reason: issue.Reason}
			}
			return out
		},
		LocaleCatalogFn: func(slug string) *coreI18n.Catalog {
			return extensionAdminCatalogFS(e.themeFS(slug))
		},
		ActiveDepWarningFn: func() string {
			if err := e.ActiveThemeDependencies().BlockingError(); err != nil {
				return err.Error()
			}
			return ""
		},
		NeedsEnableFn: func() []admin.ModuleInfo {
			var out []admin.ModuleInfo
			for _, slug := range e.ActiveThemeDependencies().NeedsEnable() {
				name := slug
				if p, ok := e.PluginManager.FindBySlug(slug); ok {
					name = p.Name()
				}
				out = append(out, admin.ModuleInfo{Slug: slug, Name: name})
			}
			return out
		},
		PageTemplatesFn: func() []admin.PageTemplateOption {
			tpls := e.ActiveThemePageTemplates()
			if len(tpls) == 0 {
				return nil
			}
			out := make([]admin.PageTemplateOption, 0, len(tpls))
			for _, t := range tpls {
				if t.Template == "" {
					continue
				}
				out = append(out, admin.PageTemplateOption{Template: t.Template, Name: t.Name})
			}
			return out
		},
	})

	// Inject extension package management and developer mode
	h.SetPackageManager(e.adminPackageManager())

	// Inject cache management callbacks
	h.SetCacheCallbacks(&admin.CacheCallbacks{
		StatusFn: func() admin.CacheManagerInfo {
			info := admin.CacheManagerInfo{IsNoop: e.Cache.IsNoop()}
			switch e.Cache.L1.(type) {
			case *cache.MemoryCache:
				info.L1Type = "memory"
			default:
				info.L1Type = "noop"
			}
			switch e.Cache.L2.(type) {
			case *cache.RedisCache:
				info.L2Type = "redis"
			default:
				info.L2Type = "noop"
			}
			return info
		},
		FlushAllFn:  func() { e.Cache.Flush() },
		FlushPageFn: func() { e.Cache.L1.DeleteByPrefix("page:"); e.Cache.L2.DeleteByPrefix("page:") },
		FlushFragFn: func() { e.Cache.L1.DeleteByPrefix("frag:"); e.Cache.L2.DeleteByPrefix("frag:") },
	})

	// Inject redirect management callbacks
	h.SetRedirectCallbacks(&admin.RedirectCallbacks{
		AllFn: func() []admin.RedirectInfo {
			all := e.Redirects.All()
			result := make([]admin.RedirectInfo, len(all))
			for i, r := range all {
				result[i] = admin.RedirectInfo{
					ID:         r.ID,
					SourcePath: r.SourcePath,
					TargetPath: r.TargetPath,
					StatusCode: r.StatusCode,
					HitCount:   r.HitCount,
				}
			}
			return result
		},
		AddFn:    func(source, target string, code int) error { return e.Redirects.Add(source, target, code) },
		RemoveFn: func(source string) error { return e.Redirects.Remove(source) },
	})

	// Inject plugin management callbacks
	h.SetPluginCallbacks(&admin.PluginCallbacks{
		AllFn: func() []admin.PluginInfo {
			registered := e.PluginManager.RegisteredPlugins()
			result := make([]admin.PluginInfo, len(registered))
			for i, p := range registered {
				slug := plugin.Slug(p)
				hasSettings := e.pluginSettingsTemplate(p).Valid()
				result[i] = admin.PluginInfo{
					Name:                  p.Name(),
					DisplayName:           p.Name(),
					Slug:                  slug,
					Version:               p.Version(),
					Description:           p.Description(),
					Active:                e.PluginManager.IsActive(p.Name()),
					HasSettings:           hasSettings,
					LogoSVG:               template.HTML(extensionLogoSVG(p)),
					RequiredByActiveTheme: e.ActiveThemeRequiresPlugin(slug),
					DefaultInactive:       e.PluginManager.IsDefaultInactive(slug),
				}
			}
			return result
		},
		ActivateFn:   e.activatePluginFromAdmin,
		DeactivateFn: e.deactivatePluginFromAdmin,
		SettingsTemplateFn: func(slug string) admin.TemplateRef {
			for _, p := range e.PluginManager.ActivePlugins() {
				if plugin.Slug(p) == slug {
					return e.pluginSettingsTemplate(p)
				}
			}
			return admin.TemplateRef{}
		},
		SettingsDataFn: func(slug string) map[string]interface{} {
			for _, p := range e.PluginManager.ActivePlugins() {
				if plugin.Slug(p) == slug {
					if dp, ok := p.(plugin.SettingsDataProvider); ok {
						return dp.SettingsData()
					}
				}
			}
			return nil
		},
		SettingsValidateFn: func(slug string, settings map[string]string) error {
			for _, p := range e.PluginManager.ActivePlugins() {
				if plugin.Slug(p) == slug {
					if vp, ok := p.(plugin.SettingsValidateProvider); ok {
						return vp.ValidateSettings(settings)
					}
					return nil
				}
			}
			return nil
		},
		SettingsSaveFn: func(slug string, settings map[string]string) {
			for _, p := range e.PluginManager.ActivePlugins() {
				if plugin.Slug(p) == slug {
					if sp, ok := p.(plugin.SettingsSaveProvider); ok {
						sp.OnSettingsSave(settings)
					}
				}
			}
		},
		SettingsResourceFn: func(slug string) string {
			for _, p := range e.PluginManager.ActivePlugins() {
				if plugin.Slug(p) != slug {
					continue
				}
				if ap, ok := p.(plugin.SettingsAuthorizationProvider); ok {
					return ap.SettingsPermissionResource()
				}
				return "plugin"
			}
			return "plugin"
		},
		LocaleCatalogFn: func(slug string) *coreI18n.Catalog {
			for _, p := range e.PluginManager.RegisteredPlugins() {
				if plugin.Slug(p) == slug {
					return e.pluginAdminCatalog(p)
				}
			}
			return extensionAdminCatalog(filepath.Join("plugins", slug))
		},
	})

	// Inject sitemap generation callback (uses shared generator with transformers)
	h.SetSitemapCallbacks(&admin.SitemapCallbacks{
		GenerateFn: func() (int, error) {
			return e.Sitemap.GenerateToFile(e.SitePublicPath("sitemap.xml"))
		},
	})

	// Inject menu management callbacks
	h.SetMenuCallbacks(&admin.MenuCallbacks{
		AllFn: func() ([]admin.MenuInfo, error) {
			menus, err := e.Menus.GetAll()
			if err != nil {
				return nil, err
			}
			result := make([]admin.MenuInfo, len(menus))
			for i, m := range menus {
				result[i] = admin.MenuInfo{
					ID:       m.ID,
					Name:     m.Name,
					Location: m.Location,
					Items:    convertMenuItems(m.Items),
				}
			}
			return result, nil
		},
		GetByIDFn: func(id uint) (*admin.MenuInfo, error) {
			m, err := e.Menus.GetByID(id)
			if err != nil {
				return nil, err
			}
			info := &admin.MenuInfo{
				ID:       m.ID,
				Name:     m.Name,
				Location: m.Location,
				Items:    convertMenuItems(m.Items),
			}
			return info, nil
		},
		CreateFn: func(name, location string) error {
			m := &menu.Menu{Name: name, Location: location}
			return e.Menus.Create(m)
		},
		UpdateFn: func(id uint, name, location string) error {
			m, err := e.Menus.GetByID(id)
			if err != nil {
				return err
			}
			m.Name = name
			m.Location = location
			return e.Menus.Update(m)
		},
		DeleteFn: func(id uint) error {
			return e.Menus.Delete(id)
		},
		SaveItemsFn: func(menuID uint, items []admin.MenuItemInfo) error {
			menuItems := convertMenuItemInfoToItems(items)
			if err := e.Menus.SaveItems(menuID, menuItems); err != nil {
				return err
			}
			return nil
		},
		LocationsFn: func() []admin.MenuLocationInfo {
			locs := e.Menus.GetLocations()
			result := make([]admin.MenuLocationInfo, len(locs))
			for i, l := range locs {
				result[i] = admin.MenuLocationInfo{Name: l.Name, Label: l.Label}
			}
			return result
		},
		ReloadFn: func() { e.Menus.Reload() },
	})

	e.Admin = h
	logger.Info("Admin module initialized")
}

// activatePluginFromAdmin is the admin toggle for enabling a plugin. Runtime
// state, the persisted option, and the rebuilt registry/router are kept in step:
// a failure to persist rolls the activation back instead of reporting success.
func (e *Engine) activatePluginFromAdmin(name string) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()

	if e.PluginManager.IsActive(name) {
		return fmt.Errorf("插件「%s」已处于激活状态", name)
	}
	if err := e.PluginManager.TryActivate(name, e); err != nil {
		if errors.Is(err, plugin.ErrNotRegistered) {
			return fmt.Errorf("未找到插件「%s」", name)
		}
		return fmt.Errorf("插件「%s」启用失败：%w", name, err)
	}
	if err := e.Options.Set("plugin_active_"+name, "true"); err != nil {
		e.PluginManager.Deactivate(name, e)
		if refreshErr := e.refreshActiveThemeLocked(); refreshErr != nil {
			logger.Error("Failed to refresh runtime after plugin activation rollback", "plugin", name, "error", refreshErr)
			e.rebuildRouter()
		}
		return fmt.Errorf("插件「%s」激活状态保存失败：%w", name, err)
	}
	if e.Cache != nil {
		e.Cache.Flush()
	}
	// Rebuild the registry (re-fires content.register_types so the plugin's
	// content types/admin nav/routes appear) then the router.
	if err := e.refreshActiveThemeLocked(); err != nil {
		e.rebuildRouter()
		return fmt.Errorf("插件「%s」已激活，但刷新主题运行时失败：%w", name, err)
	}
	return nil
}

// deactivatePluginFromAdmin is the admin toggle for disabling a plugin.
func (e *Engine) deactivatePluginFromAdmin(name string) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()

	if !e.PluginManager.IsActive(name) {
		return fmt.Errorf("插件「%s」未激活", name)
	}
	// Guard: the active theme may declare a hard dependency on this plugin.
	if e.ActiveThemeRequiresPlugin(name) {
		return fmt.Errorf("当前主题「%s」依赖插件「%s」，请先切换主题再停用", e.ActiveThemeName(), name)
	}
	if err := e.PluginManager.CanDeactivate(name, e); err != nil {
		return err
	}
	if !e.PluginManager.Deactivate(name, e) {
		return fmt.Errorf("停用插件「%s」失败", name)
	}
	// Persist as "false" rather than deleting, so LoadPlugin can distinguish
	// "user deactivated" from "first run". If that write fails the plugin is
	// re-activated: otherwise it would silently come back on the next restart.
	if err := e.Options.Set("plugin_active_"+name, "false"); err != nil {
		e.PluginManager.Activate(name, e)
		if refreshErr := e.refreshActiveThemeLocked(); refreshErr != nil {
			logger.Error("Failed to refresh runtime after plugin deactivation rollback", "plugin", name, "error", refreshErr)
			e.rebuildRouter()
		}
		return fmt.Errorf("插件「%s」停用状态保存失败：%w", name, err)
	}
	if e.Cache != nil {
		e.Cache.Flush()
	}
	// Rebuild the registry so the plugin's content types/nav/routes are
	// dropped, then the router.
	if err := e.refreshActiveThemeLocked(); err != nil {
		e.rebuildRouter()
		return fmt.Errorf("插件「%s」已停用，但刷新主题运行时失败：%w", name, err)
	}
	return nil
}

// convertMenuItems converts menu.Item slice to admin.MenuItemInfo slice.
func convertMenuItems(items []menu.Item) []admin.MenuItemInfo {
	result := make([]admin.MenuItemInfo, len(items))
	for i, item := range items {
		result[i] = admin.MenuItemInfo{
			ID:        item.ID,
			ParentID:  item.ParentID,
			Title:     item.Title,
			URL:       item.URL,
			Target:    item.Target,
			ContentID: item.ContentID,
			SortOrder: item.SortOrder,
			Children:  convertMenuItems(item.Children),
		}
	}
	return result
}

// convertMenuItemInfoToItems converts admin.MenuItemInfo (with nested children) to menu.Item slice.
func convertMenuItemInfoToItems(infos []admin.MenuItemInfo) []menu.Item {
	result := make([]menu.Item, len(infos))
	for i, info := range infos {
		result[i] = menu.Item{
			Title:     info.Title,
			URL:       info.URL,
			Target:    info.Target,
			ContentID: info.ContentID,
			SortOrder: info.SortOrder,
			Children:  convertMenuItemInfoToItems(info.Children),
		}
	}
	return result
}

// Start starts the HTTP server.
//
// It serves through the same HandlerSwitcher path as cmd/server, so router
// rebuilds after theme switches or plugin toggles take effect without a
// restart. Start blocks until the server stops; it returns nil after a
// graceful Shutdown and the listener error otherwise.
func (e *Engine) Start() error {
	if e.Router == nil {
		e.SetupRouter()
	}
	switcher := &HandlerSwitcher{}
	switcher.Set(e.Router)
	previous := e.OnRouterRebuild
	e.OnRouterRebuild = func(next http.Handler) {
		switcher.Set(next)
		if previous != nil {
			previous(next)
		}
	}

	addr := fmt.Sprintf("%s:%d", e.Config.Server.Host, e.Config.Server.Port)
	server := &http.Server{
		Addr:         addr,
		Handler:      switcher,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	e.mu.Lock()
	e.server = server
	e.mu.Unlock()

	logger.Info("GoPress starting", "addr", addr)
	e.Hooks.DoAction(context.Background(), "engine.start")

	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// MarkReady reports that the runtime is fully assembled. BuildAndBootstrap
// calls it as its last step; custom composition roots should do the same.
func (e *Engine) MarkReady() {
	e.ready.Store(true)
}

// BeginShutdown flips readiness to false without tearing anything down, so a
// caller can stop advertising the instance before draining connections.
func (e *Engine) BeginShutdown() {
	e.shuttingDown.Store(true)
}

// Readiness reports whether the engine can serve traffic: it is assembled,
// not shutting down, and the database answers a ping. The returned reason is
// a stable, non-sensitive token suitable for a public probe response.
func (e *Engine) Readiness(ctx context.Context) (bool, string) {
	switch {
	case e.shuttingDown.Load():
		return false, "shutting_down"
	case !e.ready.Load():
		return false, "starting"
	case e.DB == nil:
		return false, "database"
	}
	sqlDB, err := e.DB.DB()
	if err != nil {
		return false, "database"
	}
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		return false, "database"
	}
	return true, ""
}

func (e *Engine) serveReadiness(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if ok, reason := e.Readiness(c.Request.Context()); !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not_ready", "reason": reason})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ready"})
}

// Shutdown gracefully stops the engine.
//
// Order matters: readiness flips first, then the server owned by Start (if
// any) drains in-flight requests, then extensions stop producing work
// (engine.shutdown hook and plugin.Stopper), then the scheduler and worker
// pool drain within ctx, and finally caches and the database close. Callers
// that run their own http.Server (cmd/server) must shut it down before calling
// this. Shutdown is idempotent; later calls return the first result.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.shutdownOnce.Do(func() {
		e.shutdownErr = e.shutdown(ctx)
	})
	return e.shutdownErr
}

func (e *Engine) shutdown(ctx context.Context) error {
	e.BeginShutdown()
	logger.Info("GoPress shutting down...")
	var errs []error

	e.mu.RLock()
	server := e.server
	e.mu.RUnlock()
	if server != nil {
		if err := server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, fmt.Errorf("http server: %w", err))
		}
	}

	if e.Hooks != nil {
		e.Hooks.DoAction(ctx, "engine.shutdown")
	}
	if err := e.stopPlugins(ctx); err != nil {
		errs = append(errs, err)
	}
	if e.migrationCancel != nil {
		e.migrationCancel()
	}
	if err := e.WaitOnlineMigrations(ctx); err != nil {
		errs = append(errs, fmt.Errorf("online migrations: %w", err))
	}

	// Stop producers before draining the queue they feed.
	if e.Sched != nil {
		e.Sched.Stop()
	}
	if e.Workers != nil {
		if err := e.Workers.ShutdownContext(ctx); err != nil {
			errs = append(errs, fmt.Errorf("worker pool: %w", err))
		}
	}
	if e.apiLimiter != nil {
		e.apiLimiter.Stop()
	}

	if e.Cache != nil {
		for _, level := range []cache.Cache{e.Cache.L1, e.Cache.L2} {
			if closer, ok := level.(interface{ Close() error }); ok {
				if err := closer.Close(); err != nil {
					errs = append(errs, fmt.Errorf("cache: %w", err))
				}
			}
		}
	}
	if e.DB != nil {
		if sqlDB, err := e.DB.DB(); err == nil {
			if err := sqlDB.Close(); err != nil {
				errs = append(errs, fmt.Errorf("database: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// stopPlugins calls Stop on every active plugin implementing plugin.Stopper,
// in reverse registration order. It holds lifecycleMu so an admin toggle
// cannot race the shutdown, and a panicking Stop is contained.
func (e *Engine) stopPlugins(ctx context.Context) error {
	if e.PluginManager == nil {
		return nil
	}
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()

	active := e.PluginManager.ActivePlugins()
	var errs []error
	for i := len(active) - 1; i >= 0; i-- {
		stopper, ok := active[i].(plugin.Stopper)
		if !ok {
			continue
		}
		name := active[i].Name()
		err := worker.RunTask(ctx, worker.Task{Name: "plugin-stop:" + name, Fn: stopper.Stop})
		if err != nil {
			logger.Error("Plugin stop failed", "plugin", name, "error", err)
			errs = append(errs, fmt.Errorf("plugin %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// --- App interface implementation ---
// These methods expose engine capabilities to themes via the theme.App interface.

func (e *Engine) Database() *gorm.DB               { return e.DB }
func (e *Engine) ContentRepo() *content.Repository { return e.Content }
func (e *Engine) CommentService() *comment.Service { return e.Comments }
func (e *Engine) PublicSubmissionService() *content.PublicSubmissionService {
	return e.PublicSubmissions
}
func (e *Engine) TaxonomyRepo() *taxonomy.Repository     { return e.Taxonomy }
func (e *Engine) ContentRegistry() *content.Registry     { return e.Registry }
func (e *Engine) OptionsStore() *option.Store            { return e.Options }
func (e *Engine) RewriteEngine() *rewrite.Engine         { return e.Rewrite }
func (e *Engine) SEOBuilder() *rewrite.SEOBuilder        { return e.SEO }
func (e *Engine) MenuStore() *menu.Store                 { return e.Menus }
func (e *Engine) MediaRepo() *media.Repository           { return e.Media }
func (e *Engine) I18nManager() *coreI18n.Manager         { return e.I18n }
func (e *Engine) HookBus() *hook.Bus                     { return e.Hooks }
func (e *Engine) MailSender() coreMail.Sender            { return e.Mail }
func (e *Engine) PublicAuthenticator() *user.PublicAuth  { return e.FrontendAuth }
func (e *Engine) AgentToolRegistry() *coreAgent.Registry { return e.AgentTools }
func (e *Engine) AgentExecutor() *coreAgent.Executor     { return e.AgentExec }
func (e *Engine) AgentCredentialService() *coreAgent.CredentialService {
	return e.AgentCredentials
}
func (e *Engine) AgentAuditStore() *coreAgent.AuditStore { return e.AgentAudit }
func (e *Engine) AgentToolPolicy() *coreAgent.Policy     { return e.AgentPolicy }
func (e *Engine) AdminAuth() *user.Auth                  { return e.Auth }
func (e *Engine) RBACManager() *user.RBAC                { return e.RBAC }
func (e *Engine) PublicSiteURL() string {
	if e == nil || e.Config == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(e.Config.Site.URL), "/")
}
func (e *Engine) PublicAuthProviders() []user.ProviderDescriptor {
	if e == nil || e.AuthProviders == nil || e.RegistrationPolicy == nil || !e.RegistrationPolicy.ExternalLoginEnabled() {
		return nil
	}
	return e.AuthProviders.All()
}

var _ plugin.AgentHost = (*Engine)(nil)

// CanPublicUser applies core RBAC to the authenticated public account in the
// request context. It deliberately carries no identity-provider information.
func (e *Engine) CanPublicUser(c *gin.Context, resource, action string) bool {
	if e == nil || e.RBAC == nil {
		return false
	}
	account := user.CurrentUser(c)
	return account != nil && account.IsActive && e.RBAC.Can(account.Role, resource, action)
}

func (e *Engine) SiteTimezone() string {
	if e != nil && e.Options != nil {
		if tz := strings.TrimSpace(e.Options.Get("site_timezone")); tz != "" && config.IsValidTimezone(tz) {
			return tz
		}
	}
	if e != nil && e.Config != nil {
		if tz := strings.TrimSpace(e.Config.Site.Timezone); tz != "" && config.IsValidTimezone(tz) {
			return tz
		}
	}
	return config.DefaultTimezoneName()
}

func (e *Engine) SiteLocation() *time.Location {
	loc, _ := config.LoadTimezone(e.SiteTimezone())
	return loc
}

// Compile-time check: Engine implements theme.App.
var _ coreTheme.App = (*Engine)(nil)
var _ plugin.MailProvider = (*Engine)(nil)
var _ plugin.PublicAuthHost = (*Engine)(nil)
