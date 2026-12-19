// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

// Default front-end runtime shared by themes.
//
// BaseTheme turns the core content model into rendered pages so a theme only
// supplies templates, assets, and its own custom routes. ServeHTTP is the
// front controller the Engine's NoRoute dispatcher calls for every public
// request. It tries, in order: theme routes registered with AddRoute (HEAD
// falls back to GET), the home page, then rewrite.Engine resolution into a
// taxonomy archive, a content archive, or a single item, and finally 404.
//
// Two template systems are supported. Page bundles (templates/pages/*.tmpl
// compiled with LoadPageBundle around layouts/base.tmpl and partials/) are
// tried first, using names derived from the content type, its rewrite slug,
// and the type's declared templates; a per-item page_template meta can select
// a bundle explicitly. Otherwise the WordPress-style hierarchy in hierarchy.go
// is resolved against the classic template set. Both execute the "base"
// template.
//
// Every query goes through the request's content and taxonomy scopes, so
// plugins such as multilang can partition results without the theme knowing.
// Archives list published items only, and single views 404 for anything not
// published or scheduled for later. SEO metadata comes from the shared
// SEOBuilder plus site option overrides, and BaseFuncMap provides the helpers
// every theme template can rely on, including the read-only data functions in
// datafuncs.go.

package theme

import (
	"context"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/0xmattg/go-press/core/assets"
	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/frontend"
	"github.com/0xmattg/go-press/core/hook"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/mail"
	coreMedia "github.com/0xmattg/go-press/core/media"
	"github.com/0xmattg/go-press/core/menu"
	"github.com/0xmattg/go-press/core/option"
	"github.com/0xmattg/go-press/core/rewrite"
	"github.com/0xmattg/go-press/core/taxonomy"
	"github.com/0xmattg/go-press/core/user"
	"github.com/0xmattg/go-press/pkg/logger"
	"github.com/0xmattg/go-press/version"

	"github.com/gin-gonic/gin"
)

// RouteHandler describes an optional theme-owned route.
//
// BaseTheme stores custom routes internally, but this struct is useful for
// themes that want to keep a declarative route list before registration.
type RouteHandler struct {
	Method  string // "GET" or "POST"
	Path    string // e.g. "/about", "/contact"
	Handler gin.HandlerFunc
}

// BaseTheme provides the default front-end runtime for themes.
//
// Themes embed BaseTheme and gain:
//   - URL resolution via core rewrite engine
//   - Template hierarchy (WordPress-style fallback)
//   - SEO meta injection
//   - Common template functions
//
// Themes only need to:
//  1. Register their content types in Setup()
//  2. Provide templates following the naming convention
//  3. Optionally register custom static-page routes (e.g. /about, /contact)
type BaseTheme struct {
	App              App
	ThemeDir         string
	Templates        *TemplateEngine
	PageTemplates    map[string]*template.Template
	CustomRoutes     map[string]map[string]gin.HandlerFunc // path → method → handler
	archivePageSizes map[string]int
	customFuncMap    template.FuncMap
	fileConfig       *FileConfig    // full theme.toml parsed from the embedded copy
	meta             Config         // [theme] metadata (single source of truth, baked in)
	requires         RequiresConfig // [requires] dependency block
	assetFS          fs.FS          // theme files when initialized with InitBaseFS

	// LayoutFallbacks wrap core's generic blocks in the theme's layout for
	// pages the theme has no template for (see LoadLayoutFallbacks).
	LayoutFallbacks *LayoutFallbacks
}

// InitBase initializes the BaseTheme. Call this from the theme constructor.
//
// themeTOML is the theme's own theme.toml content (via //go:embed theme.toml in
// the theme package), so metadata, dependencies, and content types are baked
// into the binary — the same way plugins embed plugin.toml — rather than read
// from disk at runtime. extraFuncs are merged after common engine functions, so
// theme-specific helpers can add names without reimplementing the shared FuncMap.
//
// An empty themeTOML means the theme has no embedded copy: theme.toml is then
// read from the theme directory, which suits themes whose files live outside
// the binary.
func (b *BaseTheme) InitBase(app App, themeDir, themeTOML string, extraFuncs template.FuncMap) {
	b.initBase(app, themeDir, nil, themeTOML, extraFuncs)
}

func (b *BaseTheme) initBase(app App, themeDir string, builtin fs.FS, themeTOML string, extraFuncs template.FuncMap) {
	b.App = app
	b.ThemeDir = themeDir
	b.PageTemplates = make(map[string]*template.Template)
	b.CustomRoutes = make(map[string]map[string]gin.HandlerFunc)
	b.archivePageSizes = make(map[string]int)
	b.customFuncMap = extraFuncs
	b.assetFS = nil
	if builtin != nil {
		b.assetFS = assets.Resolve(themeDir, builtin, preferDiskAssets(app))
	}
	if themeTOML == "" {
		if fsys := b.files(); fsys != nil {
			if data, err := fs.ReadFile(fsys, "theme.toml"); err == nil {
				themeTOML = string(data)
			}
		}
	}
	// Parse theme.toml once. It is the single source of truth for theme
	// metadata (so Name/Version/... don't drift against hardcoded Go) and
	// declared dependencies.
	if cfg, err := ParseFileConfig(themeTOML); err == nil {
		b.fileConfig = cfg
		b.meta = cfg.Theme
		b.requires = cfg.Requires
	}
}

// InitBaseFS initializes the BaseTheme like InitBase and reads the theme's own
// files (templates/, static/, locales/, demo/) from builtin, usually the
// theme's embed.FS, instead of from themeDir. The theme can then run without
// its source directory.
//
// Outside release mode the theme directory on disk is used when it exists,
// so template and static edits show without rebuilding (assets.Resolve).
// Call InitBaseFS before LoadTemplates or LoadPageBundle.
func (b *BaseTheme) InitBaseFS(app App, themeDir string, builtin fs.FS, themeTOML string, extraFuncs template.FuncMap) {
	b.initBase(app, themeDir, builtin, themeTOML, extraFuncs)
}

// AssetFS implements AssetFSProvider. It is nil for themes initialized with
// InitBase, which read their files from TemplateDir, StaticDir and ThemeDir.
func (b *BaseTheme) AssetFS() fs.FS {
	if b == nil {
		return nil
	}
	return b.assetFS
}

// files returns the filesystem rooted at the theme directory.
func (b *BaseTheme) files() fs.FS {
	if b.assetFS != nil {
		return b.assetFS
	}
	if b.ThemeDir == "" {
		return nil
	}
	return assets.DirFS(b.ThemeDir)
}

// preferDiskAssets reports whether the engine asks extensions to read their
// directory on disk ahead of built-in files. Core's engine answers through
// PreferDiskAssets; apps without that method get the built-in files.
func preferDiskAssets(app App) bool {
	if p, ok := app.(interface{ PreferDiskAssets() bool }); ok {
		return p.PreferDiskAssets()
	}
	return false
}

const (
	defaultArchivePageSize = 20
	maxArchivePageSize     = 100
)

// SetArchivePageSize configures the number of items shown on one archive page
// for a content type. Themes use this presentation-level setting when their
// grid layout benefits from a page size other than the Core default.
func (b *BaseTheme) SetArchivePageSize(contentType string, perPage int) {
	contentType = strings.TrimSpace(contentType)
	if b == nil || contentType == "" || perPage < 1 {
		return
	}
	if perPage > maxArchivePageSize {
		perPage = maxArchivePageSize
	}
	if b.archivePageSizes == nil {
		b.archivePageSizes = make(map[string]int)
	}
	b.archivePageSizes[contentType] = perPage
}

// ArchivePageSize returns the configured page size for a content type, falling
// back to the stable Core default when the theme did not provide an override.
func (b *BaseTheme) ArchivePageSize(contentType string) int {
	if b != nil {
		if perPage := b.archivePageSizes[strings.TrimSpace(contentType)]; perPage > 0 {
			return perPage
		}
	}
	return defaultArchivePageSize
}

// FileConfig implements FileConfigProvider: the full theme.toml parsed from the
// embedded copy (metadata, content types, menu locations, dependencies).
func (b *BaseTheme) FileConfig() *FileConfig { return b.fileConfig }

// Requires implements RequirementsProvider: the theme's declared plugin/core
// dependencies from theme.toml [requires]. Empty when none are declared.
func (b *BaseTheme) Requires() RequiresConfig { return b.requires }

// Name/Version/Description/Author return the theme metadata declared in
// theme.toml's [theme] block. Themes embedding BaseTheme get these for free and
// should not hardcode them in Go — that is exactly the drift this removes. A
// theme may still override any of them when it needs computed values.
func (b *BaseTheme) Name() string        { return b.meta.Name }
func (b *BaseTheme) Version() string     { return b.meta.Version }
func (b *BaseTheme) Description() string { return b.meta.Description }
func (b *BaseTheme) Author() string      { return b.meta.Author }

// LogoSVG implements the optional LogoProvider interface: it returns the raw SVG
// markup from static/logo.svg in the theme directory, or "" when absent. Every
// theme embedding BaseTheme gets this for free — dropping a static/logo.svg file
// is enough to show a logo on the admin theme card. Core sanitizes the markup
// before rendering it.
func (b *BaseTheme) LogoSVG() string {
	if b == nil {
		return ""
	}
	fsys := b.files()
	if fsys == nil {
		return ""
	}
	data, err := fs.ReadFile(fsys, "static/logo.svg")
	if err != nil {
		return ""
	}
	return string(data)
}

// AddRoute registers a custom theme route such as /about or /contact.
//
// Custom routes take priority over rewrite-engine resolution. Use them for
// static pages or special workflows that are part of a theme's front-end
// experience but are not represented as Content rows.
func (b *BaseTheme) AddRoute(method, path string, handler gin.HandlerFunc) {
	if b.CustomRoutes[path] == nil {
		b.CustomRoutes[path] = make(map[string]gin.HandlerFunc)
	}
	b.CustomRoutes[path][method] = handler
}

// MailSender returns the core mail sender for theme-owned workflows.
//
// Prefer using it from handlers or services after user input has been validated.
// Templates should not send mail directly.
func (b *BaseTheme) MailSender() mail.Sender {
	if b == nil || b.App == nil {
		return nil
	}
	return b.App.MailSender()
}

// LoadTemplates compiles all templates using the core TemplateEngine
// with merged common + theme-specific function maps.
func (b *BaseTheme) LoadTemplates(t Theme) {
	pageTemplates, err := LoadAllPageBundles(t)
	if err != nil {
		logger.Error("BaseTheme: failed to load page templates", "error", err)
	} else {
		b.PageTemplates = pageTemplates
	}

	b.Templates = NewTemplateEngine(t)
	if err := b.Templates.Load(); err != nil {
		logger.Error("BaseTheme: failed to load templates", "error", err)
	}

	b.LayoutFallbacks = nil
	if fallbacks, err := LoadLayoutFallbacks(t); err != nil {
		logger.Warn("BaseTheme: pages without a template use the standalone fallback", "theme", t.Name(), "reason", err)
	} else {
		b.LayoutFallbacks = fallbacks
	}
}

// BaseFuncMap returns shared template helpers plus theme-specific functions.
//
// The merged map includes URL builders, SEO renderers, menu lookup, hook slots,
// responsive image helpers, and i18n helpers when their backing engine services
// are available. Missing services degrade to omitted helpers rather than
// panicking during template load.
func (b *BaseTheme) BaseFuncMap() template.FuncMap {
	engineFuncs := template.FuncMap{
		"archivePageURL":    archivePageURL,
		"archivePageWindow": archivePageWindow,
	}
	if b.App != nil {
		siteLoc := b.App.SiteLocation()
		if siteLoc == nil {
			siteLoc = time.Local
		}
		engineFuncs["formatDate"] = func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.In(siteLoc).Format("Jan 2, 2006")
		}
		engineFuncs["formatDateTime"] = func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.In(siteLoc).Format("2006-01-02 15:04")
		}
		engineFuncs["currentYear"] = func() int { return time.Now().In(siteLoc).Year() }
		rw := b.App.RewriteEngine()
		seo := b.App.SEOBuilder()
		if rw != nil {
			engineFuncs["buildURL"] = rw.BuildURL
			engineFuncs["archiveURL"] = rw.BuildArchiveURL
			engineFuncs["taxonomyURL"] = rw.BuildTaxonomyURL
			engineFuncs["contentURL"] = func(item interface{}, fallbackType string) string {
				if url := stringField(item, "URL"); url != "" {
					return url
				}
				slug := stringField(item, "Slug")
				if slug == "" {
					return "/"
				}
				contentType := stringField(item, "Type")
				if contentType == "" {
					contentType = fallbackType
				}
				if contentType == "" {
					return "/" + strings.TrimPrefix(slug, "/")
				}
				return rw.BuildURL(contentType, slug)
			}
		}
		if seo != nil {
			engineFuncs["faviconLinks"] = rewrite.FaviconLinks
			engineFuncs["seoHead"] = func(meta rewrite.SEOMeta) template.HTML {
				return seo.RenderHead(meta)
			}
			// seoHeadFor accepts the entire template root context and renders
			// SEO head HTML if a SEO field/key exists with a SEOMeta value.
			// Returns empty string otherwise. Works on both map[string]any
			// (gin.H) and custom struct data — themes that wrap data in their
			// own struct don't need to add a SEO field for templates to be
			// safe; missing field just renders nothing.
			engineFuncs["seoHeadFor"] = func(data interface{}) template.HTML {
				if data == nil {
					return ""
				}
				v := reflect.ValueOf(data)
				if v.Kind() == reflect.Ptr {
					if v.IsNil() {
						return ""
					}
					v = v.Elem()
				}
				var seoVal reflect.Value
				switch v.Kind() {
				case reflect.Map:
					seoVal = v.MapIndex(reflect.ValueOf("SEO"))
				case reflect.Struct:
					seoVal = v.FieldByName("SEO")
				default:
					return ""
				}
				if !seoVal.IsValid() {
					return ""
				}
				if seoVal.Kind() == reflect.Interface {
					seoVal = seoVal.Elem()
				}
				if !seoVal.IsValid() {
					return ""
				}
				meta, ok := seoVal.Interface().(rewrite.SEOMeta)
				if !ok {
					return ""
				}
				return seo.RenderHead(meta)
			}
		}
		if sa, ok := b.App.(ShortcodeApp); ok {
			engineFuncs["doShortcode"] = func(s string, data ...interface{}) template.HTML {
				return renderShortcodes(sa, s, data)
			}
			engineFuncs["stripShortcodes"] = sa.StripShortcodes
		}
		ms := b.App.MenuStore()
		if ms != nil {
			engineFuncs["menuByLocation"] = func(location string) *menu.Menu {
				return ms.GetByLocation(location)
			}
		}
		if hooks := b.App.HookBus(); hooks != nil {
			engineFuncs["widgetArea"] = func(area string, data ...interface{}) template.HTML {
				return renderWidgetArea(hooks, area, data)
			}
			engineFuncs["hasWidgets"] = func(area string, data ...interface{}) bool {
				return areaHasWidgets(hooks, area, data)
			}
			engineFuncs["renderHook"] = func(name string, data interface{}, extra ...interface{}) template.HTML {
				if name == "" {
					return ""
				}
				args := append([]interface{}{data}, extra...)
				if ctx := templateGinContext(data); ctx != nil && !containsGinContext(args) {
					args = append(args, ctx)
				}
				output := hooks.ApplyFilter(name, template.HTML(""), args...)
				switch v := output.(type) {
				case template.HTML:
					return v
				case string:
					return template.HTML(v)
				default:
					return template.HTML(fmt.Sprint(v))
				}
			}
		}
		hooks := b.App.HookBus()
		// accountActions lists the entries extensions add to the signed-in
		// member's account page (hook.UserAccountActions). It takes the
		// page data or its gin context.
		engineFuncs["accountActions"] = func(data interface{}) []user.AccountAction {
			c := templateGinContext(data)
			if hooks == nil || c == nil || !user.IsLoggedIn(c) {
				return nil
			}
			list, ok := hooks.ApplyFilter(hook.UserAccountActions, []user.AccountAction{}, c).([]user.AccountAction)
			if !ok {
				return nil
			}
			return user.NormalizeAccountActions(list)
		}
		// accountProfile gives the signed-in member's profile form its data:
		// where it posts, whether they may edit, the current values, the
		// result of the last submission and the limits. It returns nil for
		// visitors who are not signed in, and is computed once per request.
		engineFuncs["accountProfile"] = func(data interface{}) *user.AccountProfileView {
			c := templateGinContext(data)
			account := user.CurrentUser(c)
			if c == nil || account == nil || !account.IsActive {
				return nil
			}
			if cached, ok := c.Get(accountProfileCacheKey); ok {
				if view, ok := cached.(*user.AccountProfileView); ok {
					return view
				}
			}
			view := &user.AccountProfileView{
				FormURL: user.AccountProfilePath, DisplayName: account.DisplayName, AvatarURL: account.AvatarURL,
				MaxDisplayName: user.MaxDisplayNameRunes, MaxBio: user.MaxBioRunes,
				MaxAvatarMB: coreMedia.MaxAvatarBytes >> 20, AvatarAccept: coreMedia.AvatarAccept,
			}
			if view.DisplayName == "" {
				view.DisplayName = account.Username
			}
			if authz, ok := b.App.(PublicAuthorizationApp); ok {
				view.CanEdit = authz.CanPublicUser(c, "profile", "update")
			}
			if profiles, ok := b.App.(ProfileApp); ok {
				if bio, err := profiles.ProfileBio(account.ID); err == nil {
					view.Bio = bio
				}
			}
			view.Saved, view.Error = user.ProfileResult(c.Request)
			c.Set(accountProfileCacheKey, view)
			return view
		}
		// userBadges lists the public badges extensions give a member
		// (hook.UserPublicBadges), for showing next to their name. It takes
		// the page data or its gin context and a user ID; results are kept
		// for the rest of the request, so a member who appears many times on
		// a page is looked up once.
		engineFuncs["userBadges"] = func(data interface{}, id interface{}) []user.PublicBadge {
			c := templateGinContext(data)
			userID, ok := badgeUserID(id)
			if hooks == nil || c == nil || !ok {
				return nil
			}
			cache, _ := c.Get(publicBadgesCacheKey)
			byUser, _ := cache.(map[uint][]user.PublicBadge)
			if byUser == nil {
				byUser = map[uint][]user.PublicBadge{}
				c.Set(publicBadgesCacheKey, byUser)
			}
			if badges, done := byUser[userID]; done {
				return badges
			}
			list, _ := hooks.ApplyFilter(hook.UserPublicBadges, []user.PublicBadge{}, userID, c).([]user.PublicBadge)
			badges := user.NormalizePublicBadges(list)
			byUser[userID] = badges
			return badges
		}
		engineFuncs["currentUser"] = user.CurrentUserView
		engineFuncs["isLoggedIn"] = user.IsLoggedIn
		engineFuncs["loginURL"] = user.LoginURL
		engineFuncs["loginProviderURL"] = user.LoginProviderURL
		engineFuncs["logoutURL"] = user.LogoutURL
		engineFuncs["loginProviders"] = func() []user.ProviderDescriptor {
			authApp, ok := b.App.(PublicAuthApp)
			if !ok {
				return nil
			}
			return authApp.PublicAuthProviders()
		}
		engineFuncs["canCurrentUser"] = func(c *gin.Context, resource, action string) bool {
			authz, ok := b.App.(PublicAuthorizationApp)
			return ok && authz.CanPublicUser(c, resource, action)
		}
		if mediaRepo := b.App.MediaRepo(); mediaRepo != nil {
			engineFuncs["responsiveImage"] = func(src, alt, className, sizes, loading string) template.HTML {
				return renderResponsiveImage(mediaRepo, src, alt, imageAttrs{
					Class:   className,
					Sizes:   sizes,
					Loading: loading,
				})
			}
			engineFuncs["responsiveImagePriority"] = func(src, alt, className, sizes string) template.HTML {
				return renderResponsiveImage(mediaRepo, src, alt, imageAttrs{
					Class:         className,
					Sizes:         sizes,
					Loading:       "eager",
					FetchPriority: "high",
				})
			}
			engineFuncs["responsiveImagePreload"] = func(src, sizes string) template.HTML {
				return renderResponsivePreload(mediaRepo, src, sizes)
			}
		}
		i18nMgr := b.App.I18nManager()
		if i18nMgr != nil {
			engineFuncs["T"] = func(c *gin.Context, msgID string) string {
				return i18nMgr.Translate(c, msgID)
			}
			// currentLang returns the current request language code (e.g. "zh")
			// or the configured default if no language middleware has set it.
			engineFuncs["currentLang"] = func(c *gin.Context) string {
				if c != nil {
					if v, ok := c.Get("current_lang"); ok {
						if s, ok := v.(string); ok && s != "" {
							return s
						}
					}
				}
				return i18nMgr.DefaultLang()
			}
			// langPrefixURL prepends the current request language prefix to a path
			// (no prefix for the default language). Themes use this for SEO-clean
			// internal links like /zh/products/xxx so the language stays consistent.
			engineFuncs["langPrefixURL"] = func(c *gin.Context, path string) string {
				return LanguagePrefixURL(c, i18nMgr, path)
			}
		}
	}
	funcs := MergeFuncMap(CommonFuncMap(), engineFuncs, b.customFuncMap)
	// The runtime version has one authoritative source. Themes may consume this
	// helper, but cannot replace it with a stale theme-local version string.
	funcs["goPressVersion"] = version.String
	// uiScript loads core's front-end interaction script. It is core's: a
	// theme function of the same name cannot point it at another file.
	funcs["uiScript"] = frontend.ScriptTag
	// safeHTML is a framework trust boundary. Themes may add helpers, but they
	// must not replace rich-text sanitization with an unchecked conversion.
	funcs["safeHTML"] = func(s string) template.HTML {
		return template.HTML(content.SanitizeHTML(s))
	}
	// embedHTML is the trust boundary for the per-page embed field: it renders
	// pasted iframe/embed markup through the iframe-allowlist sanitizer, so a
	// page can carry a third-party widget without opening a raw-HTML/script hole.
	funcs["embedHTML"] = func(s string) template.HTML {
		return template.HTML(content.SanitizeEmbed(s))
	}
	// The data functions enforce public visibility and the per-request
	// budget, and package checks rely on their names, so a theme function of
	// the same name cannot replace them.
	for name, fn := range b.dataFuncMap() {
		funcs[name] = fn
	}
	return funcs
}

func containsGinContext(args []interface{}) bool {
	for _, arg := range args {
		if _, ok := arg.(*gin.Context); ok {
			return true
		}
	}
	return false
}

// publicBadgesCacheKey holds a request's userBadges results by user ID;
// accountProfileCacheKey holds its accountProfile result.
const (
	publicBadgesCacheKey   = "gopress.public_badges"
	accountProfileCacheKey = "gopress.account_profile"
)

// badgeUserID accepts the integer types templates pass for a user ID and
// reports false for anything else or for 0.
func badgeUserID(id interface{}) (uint, bool) {
	var n int64
	switch v := id.(type) {
	case uint:
		return v, v > 0
	case uint64:
		return uint(v), v > 0
	case uint32:
		return uint(v), v > 0
	case int:
		n = int64(v)
	case int64:
		n = v
	case int32:
		n = int64(v)
	default:
		return 0, false
	}
	return uint(n), n > 0
}

// renderShortcodes sanitizes untrusted content first, then expands
// shortcodes, whose handlers own the escaping of what they emit.
func renderShortcodes(sa ShortcodeApp, s string, data []interface{}) template.HTML {
	var pageData interface{}
	if len(data) > 0 {
		pageData = data[0]
	}
	ctx := context.Background()
	if c := templateGinContext(pageData); c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	return sa.RenderShortcodes(ctx, content.SanitizeHTML(s), pageData)
}

func templateGinContext(data interface{}) *gin.Context {
	if data == nil {
		return nil
	}
	if c, ok := data.(*gin.Context); ok {
		return c
	}

	v := reflect.ValueOf(data)
	for v.IsValid() && v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return nil
	}

	switch v.Kind() {
	case reflect.Map:
		key := reflect.ValueOf("Ctx")
		if key.Type().AssignableTo(v.Type().Key()) {
			val := v.MapIndex(key)
			if val.IsValid() {
				if val.Kind() == reflect.Interface {
					val = val.Elem()
				}
				if val.IsValid() && val.CanInterface() {
					if c, ok := val.Interface().(*gin.Context); ok {
						return c
					}
				}
			}
		}
	case reflect.Struct:
		field := v.FieldByName("Ctx")
		if field.IsValid() && field.CanInterface() {
			if c, ok := field.Interface().(*gin.Context); ok {
				return c
			}
		}
	}
	return nil
}

// ServeHTTP implements the default front-end request handling:
//  1. Check custom routes (static pages)
//  2. Resolve URL via rewrite engine → content type
//  3. Find template via hierarchy
//  4. Render with SEO meta
func (b *BaseTheme) ServeHTTP(c *gin.Context) {
	path := c.Request.URL.Path
	method := c.Request.Method

	// 1. Check custom static-page routes
	if methods, ok := b.CustomRoutes[path]; ok {
		if handler, ok := methods[method]; ok {
			handler(c)
			return
		}
		// Try GET fallback for HEAD
		if method == "HEAD" {
			if handler, ok := methods["GET"]; ok {
				handler(c)
				return
			}
		}
	}

	// 2. Home page
	if path == "/" {
		b.renderHome(c)
		return
	}

	// 3. Resolve URL via rewrite engine
	if b.App == nil || b.App.RewriteEngine() == nil {
		b.render404(c)
		return
	}
	route := b.App.RewriteEngine().Resolve(path)
	if route == nil {
		b.render404(c)
		return
	}

	if route.IsTaxonomy {
		b.renderTaxonomy(c, route)
	} else if route.IsArchive {
		b.renderArchive(c, route)
	} else {
		b.renderSingle(c, route)
	}
}

// renderHome renders the home page: the front-page, home or index page
// bundle, else the classic front-page.tmpl → home.tmpl → index.tmpl.
func (b *BaseTheme) renderHome(c *gin.Context) {
	tmpl := b.resolvePageTemplate(HomePageNames())
	if tmpl == nil {
		tmpl = b.Templates.Resolve(ResolveTemplate("", "", "", "", false, true, false))
	}
	if tmpl == nil {
		c.String(http.StatusInternalServerError, "No home template found")
		return
	}

	data := b.buildBaseData(c, "Home")

	// Inject SEO
	if b.App != nil && b.App.SEOBuilder() != nil {
		desc := ""
		if b.App.OptionsStore() != nil {
			desc = b.App.OptionsStore().Get("site_description")
		}
		seo := b.App.SEOBuilder().ForHome(desc)
		ApplySiteOptionOverridesForRequest(c, b.App, &seo)
		data["SEO"] = seo
	}

	b.executeTemplate(c, tmpl, data)
}

// renderArchive renders an archive listing page with template hierarchy.
func (b *BaseTheme) renderArchive(c *gin.Context, route *rewrite.ResolvedRoute) {
	typeDef := b.App.ContentRegistry().GetType(route.ContentType)
	pageTmpl := b.resolvePageTemplate(archivePageCandidates(route.ContentType, typeDef))
	var tmpl *template.Template
	if pageTmpl == nil && b.Templates != nil {
		candidates := ResolveTemplate(route.ContentType, "", "", "", true, false, false)
		tmpl = b.Templates.Resolve(candidates)
	}

	// Query published content of this type
	page := route.Page
	if page < 1 {
		page = 1
	}
	perPage := b.ArchivePageSize(route.ContentType)

	q := content.NewQuery(content.ScopedDB(c, b.App.Database())).
		Type(route.ContentType).Published()
	searchQuery := archiveSearchQuery(c)
	if searchQuery != "" {
		q = q.Search(searchQuery)
	}
	activeTaxonomy, activeTerm := archiveQueryTaxonomyFilter(c, typeDef)
	if activeTaxonomy != "" && activeTerm != "" {
		q = q.Taxonomy(activeTaxonomy, activeTerm)
	}
	result, err := q.
		OrderBy(archiveOrderField(typeDef), archiveOrderDir(typeDef)).
		Paginate(page, perPage)
	if err != nil {
		logger.Error("BaseTheme: archive query failed", "type", route.ContentType, "error", err)
		b.render404(c)
		return
	}

	data := b.buildBaseData(c, "")
	if typeDef != nil {
		data["Title"] = LocalizedArchiveTitle(c, b.App.I18nManager(), typeDef)
	}
	data["ActivePage"] = route.ContentType
	items := b.contentViews(c, result.Items)
	data["ContentType"] = route.ContentType
	data["TypeDef"] = typeDef
	data["ActiveTaxonomy"] = activeTaxonomy
	data["ActiveTerm"] = activeTerm
	data["ActiveTermSlug"] = activeTerm
	data["SearchQuery"] = searchQuery
	data["ActiveCat"] = ""
	data["ActiveTag"] = ""
	if activeTaxonomy == "category" {
		data["ActiveCat"] = activeTerm
	}
	if activeTaxonomy == "tag" {
		data["ActiveTag"] = activeTerm
	}
	data["Items"] = items
	data[pluralAlias(route.ContentType)] = items
	addLegacyListAliases(data, items)
	data["Pagination"] = result
	b.addArchiveTaxonomyData(c, data)
	if rw := b.App.RewriteEngine(); rw != nil {
		data["ArchiveURL"] = rw.BuildArchiveURL(route.ContentType)
	}

	// Inject SEO
	if b.App.SEOBuilder() != nil && typeDef != nil {
		seo := b.App.SEOBuilder().ForArchiveTitle(typeDef, LocalizedArchiveTitle(c, b.App.I18nManager(), typeDef))
		ApplySiteOptionOverridesForRequest(c, b.App, &seo)
		data["SEO"] = seo
	}

	// If theme has a template, use it
	if pageTmpl != nil {
		b.executeTemplate(c, pageTmpl, data)
		return
	}
	if tmpl != nil {
		b.executeTemplate(c, tmpl, data)
		return
	}

	// No template: core's archive block inside the theme's layout, else the
	// standalone fallback.
	if b.LayoutFallbacks != nil {
		if result.Page > 1 {
			data["FallbackPrevURL"] = archivePageURL(c, result.Page-1)
		}
		if result.Page < result.TotalPages {
			data["FallbackNextURL"] = archivePageURL(c, result.Page+1)
		}
		if b.renderLayoutFallback(c, b.LayoutFallbacks.Archive, data, http.StatusOK) {
			return
		}
	}
	if rw := b.App.RewriteEngine(); rw != nil {
		data["BuildURL"] = rw.BuildURL
	}
	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	if ferr := FallbackArchiveTemplate().Execute(c.Writer, data); ferr != nil {
		logger.Error("BaseTheme: fallback archive render error", "error", ferr)
	}
}

// renderSingle renders a single content item with template hierarchy.
func (b *BaseTheme) renderSingle(c *gin.Context, route *rewrite.ResolvedRoute) {
	// Use scoped lookup so extensions can disambiguate same-slug variants.
	// rows by language: /products/foo and /zh/products/foo each resolve to the
	// row that matches the active request scope.
	item, err := b.App.ContentRepo().FindBySlugScoped(c, route.ContentType, route.Slug)
	if err != nil || item == nil {
		b.render404(c)
		return
	}

	// Only show content a visitor may see: published, and not scheduled for
	// later. This is the same rule archive and data function queries apply.
	if !item.IsPublic(time.Now()) {
		b.render404(c)
		return
	}

	typeDef := b.App.ContentRegistry().GetType(route.ContentType)

	// Load meta up front so a per-page selected template (page_template) can
	// steer template resolution before we choose which template to render.
	meta, _ := b.App.ContentRepo().GetMeta(item.ID)
	selectedTemplate := strings.TrimSpace(meta["page_template"])

	pageTmpl := b.resolvePageTemplate(pageBundleCandidates(typeDef, route.ContentType, route.Slug, selectedTemplate))
	var tmpl *template.Template
	if pageTmpl == nil && b.Templates != nil {
		tmpl = b.Templates.Resolve(singleEngineCandidates(typeDef, route.ContentType, route.Slug, selectedTemplate))
	}

	// Load taxonomies
	var categories, tags []map[string]interface{}
	if b.App.TaxonomyRepo() != nil {
		taxRepo := b.App.TaxonomyRepo().WithContext(taxonomy.RequestContext(c))
		cats, _ := taxRepo.GetContentTaxonomies(item.ID, "category")
		for _, cat := range cats {
			categories = append(categories, taxonomyView(c, b.App, cat))
		}
		tagItems, _ := taxRepo.GetContentTaxonomies(item.ID, "tag")
		for _, tag := range tagItems {
			tags = append(tags, taxonomyView(c, b.App, tag))
		}
	}

	data := b.buildBaseData(c, item.Title)
	view := b.contentView(c, *item)
	related := b.relatedContentViews(c, route.ContentType, item.ID, 3)
	data["ActivePage"] = route.ContentType
	data["Item"] = view
	data[singularAlias(route.ContentType)] = view
	addLegacySingleAliases(data, view)
	data["Meta"] = meta
	data["Categories"] = categories
	data["Tags"] = tags
	data["Related"] = related
	data["ContentType"] = route.ContentType
	data["TypeDef"] = typeDef
	commentsOpen := contentTypeSupports(typeDef, "comments") && item.CommentStatus == "open"
	data["CommentsOpen"] = commentsOpen
	data["CanComment"] = false
	data["Comments"] = nil
	data["CommentCount"] = int64(0)
	data["CommentNotice"] = strings.TrimSpace(c.Query("comment"))
	data["CommentError"] = strings.TrimSpace(c.Query("comment_error"))
	if commentApp, ok := b.App.(CommentApp); ok && contentTypeSupports(typeDef, "comments") {
		if service := commentApp.CommentService(); service != nil {
			viewerID := uint(0)
			if account := user.CurrentUser(c); account != nil {
				viewerID = account.ID
			}
			if comments, err := service.ListVisible(item.ID, viewerID); err == nil {
				data["Comments"] = comments
			}
			if count, err := service.CountApproved(item.ID); err == nil {
				data["CommentCount"] = count
			}
		}
	}
	if authz, ok := b.App.(PublicAuthorizationApp); ok {
		data["CanComment"] = commentsOpen && authz.CanPublicUser(c, "comment", "create")
	}
	if rw := b.App.RewriteEngine(); rw != nil {
		data["ArchiveURL"] = rw.BuildArchiveURL(route.ContentType)
		data["Permalink"] = rw.BuildURL(route.ContentType, item.Slug)
	}

	// Inject SEO
	if b.App.SEOBuilder() != nil && typeDef != nil {
		seo := b.App.SEOBuilder().ForContent(item, typeDef)
		ApplySiteOptionOverridesForRequest(c, b.App, &seo)
		ApplyContentMetaSEO(b.App.HookBus(), b.App.ContentRepo(), &seo, item)
		data["SEO"] = seo
	}

	// If theme has a template, use it
	if pageTmpl != nil {
		b.executeTemplate(c, pageTmpl, data)
		return
	}
	if tmpl != nil {
		b.executeTemplate(c, tmpl, data)
		return
	}

	// No template: core's single block inside the theme's layout, else the
	// standalone fallback.
	if b.LayoutFallbacks != nil && b.renderLayoutFallback(c, b.LayoutFallbacks.Single, data, http.StatusOK) {
		return
	}
	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	if ferr := FallbackSingleTemplate().Execute(c.Writer, data); ferr != nil {
		logger.Error("BaseTheme: fallback single render error", "error", ferr)
	}
}

// renderTaxonomy renders a taxonomy term archive.
func (b *BaseTheme) renderTaxonomy(c *gin.Context, route *rewrite.ResolvedRoute) {
	if b.App.TaxonomyRepo() == nil {
		b.render404(c)
		return
	}
	taxItem, err := b.App.TaxonomyRepo().FindByTypeAndSlugContext(taxonomy.RequestContext(c), route.TaxSlug, route.TermSlug)
	if err != nil || taxItem == nil {
		b.render404(c)
		return
	}

	pageTmpl := b.resolvePageTemplate([]string{
		"taxonomy-" + route.TaxSlug + "-" + route.TermSlug,
		"taxonomy-" + route.TaxSlug,
		"taxonomy-archive",
		"taxonomy",
		"archive",
	})
	var tmpl *template.Template
	if pageTmpl == nil && b.Templates != nil {
		candidates := ResolveTemplate("", "", route.TaxSlug, route.TermSlug, false, false, false)
		tmpl = b.Templates.Resolve(candidates)
	}

	items, err := content.NewQuery(content.ScopedDB(c, b.App.Database())).
		Published().
		Types(b.registeredTypeNames()).
		TaxonomyID(taxItem.ID).
		OrderBy("published_at", "DESC").
		Get()
	if err != nil {
		b.render404(c)
		return
	}

	// Resolve term display name
	termName := taxItem.Term.Name
	taxLabel := route.TaxSlug
	if taxDef := b.App.ContentRegistry().GetTaxonomy(route.TaxSlug); taxDef != nil {
		taxLabel = taxDef.Label
	}

	data := b.buildBaseData(c, termName)
	data["Title"] = termName
	data["ActivePage"] = route.TaxSlug
	data["TaxSlug"] = route.TaxSlug
	data["TermSlug"] = route.TermSlug
	data["TaxLabel"] = taxLabel
	data["TermName"] = termName
	data["Items"] = b.taxonomyArchiveViews(c, items)

	// Taxonomy archives are canonical landing pages, not filtered variants of
	// a content-type archive. Give each term its own indexable SEO identity.
	if b.App.SEOBuilder() != nil {
		seo := b.App.SEOBuilder().ForTaxonomy(route.TaxSlug, termName, route.TermSlug)
		ApplySiteOptionOverridesForRequest(c, b.App, &seo)
		if hooks := b.App.HookBus(); hooks != nil {
			if filtered := hooks.ApplyFilter(hook.SEOTaxonomyMeta, seo, c, taxItem); filtered != nil {
				if value, ok := filtered.(rewrite.SEOMeta); ok {
					seo = value
				}
			}
		}
		data["SEO"] = seo
	}

	// If theme has a template, use it (with "base" block)
	if pageTmpl != nil {
		b.executeTemplate(c, pageTmpl, data)
		return
	}
	if tmpl != nil {
		b.executeTemplate(c, tmpl, data)
		return
	}

	// No template: core's taxonomy block inside the theme's layout, else the
	// standalone fallback (no "base" block).
	if b.LayoutFallbacks != nil && b.renderLayoutFallback(c, b.LayoutFallbacks.Taxonomy, data, http.StatusOK) {
		return
	}
	if rw := b.App.RewriteEngine(); rw != nil {
		data["BuildURL"] = rw.BuildURL
	}
	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	if ferr := FallbackTaxonomyTemplate().Execute(c.Writer, data); ferr != nil {
		logger.Error("BaseTheme: fallback taxonomy render error", "error", ferr)
	}
}

// render404 renders the 404 page: the 404 page bundle with the base layout,
// else the classic 404.tmpl → index.tmpl, else plain text.
func (b *BaseTheme) render404(c *gin.Context) {
	if tmpl := b.resolvePageTemplate([]string{NotFoundPageName}); tmpl != nil {
		data := b.notFoundData(c)
		data["Ctx"] = c
		c.Status(http.StatusNotFound)
		c.Header("Content-Type", "text/html; charset=utf-8")
		if err := tmpl.ExecuteTemplate(c.Writer, "base", data); err != nil {
			logger.Error("BaseTheme: 404 template render error", "template", tmpl.Name(), "error", err)
		}
		return
	}
	candidates := ResolveTemplate("", "", "", "", false, false, true)
	var tmpl *template.Template
	if b.Templates != nil {
		tmpl = b.Templates.Resolve(candidates)
	}
	if tmpl == nil {
		// No 404 template: core's block inside the theme's layout, else
		// plain text.
		if b.LayoutFallbacks != nil && b.renderLayoutFallback(c, b.LayoutFallbacks.NotFound, b.notFoundData(c), http.StatusNotFound) {
			return
		}
		c.String(http.StatusNotFound, "404 - Page Not Found")
		return
	}
	data := b.buildBaseData(c, "Page Not Found")
	c.Status(http.StatusNotFound)
	c.Header("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.Execute(c.Writer, data); err != nil {
		logger.Error("BaseTheme: 404 template render error", "error", err)
	}
}

// notFoundData is the page data of a "not found" response: the base data
// with a noindex SEO title.
func (b *BaseTheme) notFoundData(c *gin.Context) gin.H {
	data := b.buildBaseData(c, "Page Not Found")
	if b.App != nil && b.App.SEOBuilder() != nil {
		seo := rewrite.SEOMeta{Title: "Page Not Found | " + b.App.SEOBuilder().SiteName(), Robots: "noindex,follow"}
		ApplySiteOptionOverridesForRequest(c, b.App, &seo)
		data["SEO"] = seo
	}
	return data
}

// registeredTypeNames returns the names of all content types currently in the Registry.
// Used to scope queries so that content from unregistered (previous theme) types is excluded.
func (b *BaseTheme) registeredTypeNames() []string {
	allTypes := b.App.ContentRegistry().AllTypes()
	names := make([]string, len(allTypes))
	for i, t := range allTypes {
		names[i] = t.Name
	}
	return names
}

// buildBaseData returns common template data shared by all pages.
func (b *BaseTheme) buildBaseData(c *gin.Context, title string) gin.H {
	data := gin.H{
		"Title": title,
	}
	if b.App != nil && b.App.OptionsStore() != nil {
		data["Settings"] = b.TemplateSettings(c)
	}
	data["RecentPosts"] = b.recentPostViews(c, 3)
	return data
}

// TemplateSettings returns the site options as templates see them: a setting
// the theme declares in [[settings]] but that was never saved has its default,
// and translatable settings are translated for the request language. A saved
// empty value is kept, because it means the setting was cleared. Themes that
// build their own page data can use it for the same view.
func (b *BaseTheme) TemplateSettings(c *gin.Context) map[string]string {
	if b.App == nil || b.App.OptionsStore() == nil {
		return map[string]string{}
	}
	settings := b.App.OptionsStore().All()
	if schema, err := b.fileConfig.SettingsSchema(); err == nil {
		settings = schema.ApplyDefaults(settings)
	}
	if mgr := b.App.I18nManager(); mgr != nil && c != nil {
		settings = mgr.TranslateSettings(c, settings, option.IsTranslatable, option.AllTranslatableKeys())
	}
	return settings
}

// executeTemplate renders a resolved template with the given data.
func (b *BaseTheme) executeTemplate(c *gin.Context, tmpl *template.Template, data gin.H) {
	data["Ctx"] = c
	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(c.Writer, "base", data); err != nil {
		logger.Error("BaseTheme: template render error", "template", tmpl.Name(), "error", err)
	}
}

func (b *BaseTheme) resolvePageTemplate(candidates []string) *template.Template {
	if len(b.PageTemplates) == 0 {
		return nil
	}
	for _, name := range candidates {
		if tmpl := b.PageTemplates[name]; tmpl != nil {
			return tmpl
		}
	}
	return nil
}

func archivePageCandidates(contentType string, typeDef *content.ContentTypeDef) []string {
	candidates := []string{"archive-" + contentType}
	if typeDef != nil && typeDef.Rewrite.Slug != "" {
		candidates = append(candidates, strings.Trim(typeDef.Rewrite.Slug, "/"))
	}
	candidates = append(candidates, contentType, pluralName(contentType))
	if typeDef != nil && typeDef.Templates.Archive != "" {
		candidates = append(candidates, typeDef.Templates.Archive)
	}
	candidates = append(candidates, "archive")
	return uniqueStrings(candidates)
}

// pageBundleCandidates returns the page-bundle template names (no ".tmpl") to
// try for a single item, honoring an optional per-page selected template and
// the page hierarchy (page-{slug} → page) for rootless page types, then falling
// back to the generic single-item hierarchy. Themes without page templates keep
// their existing single-* templates; a selected template that a switched theme
// no longer provides degrades gracefully to the page/single fallbacks.
func pageBundleCandidates(typeDef *content.ContentTypeDef, contentType, slug, selectedTemplate string) []string {
	var candidates []string
	if selectedTemplate != "" {
		candidates = append(candidates, selectedTemplate)
	}
	if typeDef != nil && typeDef.Rewrite.Rootless {
		if slug != "" {
			candidates = append(candidates, "page-"+slug)
		}
		candidates = append(candidates, "page")
	}
	candidates = append(candidates, singlePageCandidates(contentType, slug, typeDef)...)
	return uniqueStrings(candidates)
}

// singleEngineCandidates is the ".tmpl" equivalent of pageBundleCandidates for
// the legacy TemplateEngine resolution path.
func singleEngineCandidates(typeDef *content.ContentTypeDef, contentType, slug, selectedTemplate string) []string {
	var candidates []string
	if selectedTemplate != "" {
		candidates = append(candidates, selectedTemplate+".tmpl")
	}
	if typeDef != nil && typeDef.Rewrite.Rootless {
		if slug != "" {
			candidates = append(candidates, "page-"+slug+".tmpl")
		}
		candidates = append(candidates, "page.tmpl")
	}
	candidates = append(candidates, ResolveTemplate(contentType, slug, "", "", false, false, false)...)
	return uniqueStrings(candidates)
}

func singlePageCandidates(contentType, slug string, typeDef *content.ContentTypeDef) []string {
	candidates := []string{}
	if slug != "" {
		candidates = append(candidates, "single-"+contentType+"-"+slug)
	}
	candidates = append(candidates, "single-"+contentType, contentType+"-detail", contentType+"_detail")
	if typeDef != nil && typeDef.Rewrite.Slug != "" {
		candidates = append(candidates, strings.Trim(typeDef.Rewrite.Slug, "/")+"-detail")
	}
	if typeDef != nil && typeDef.Templates.Single != "" {
		candidates = append(candidates, typeDef.Templates.Single)
	}
	candidates = append(candidates, "single")
	return uniqueStrings(candidates)
}

func archiveOrderField(typeDef *content.ContentTypeDef) string {
	if contentTypeSupports(typeDef, "sort_order") {
		return "sort_order"
	}
	return "published_at"
}

func archiveOrderDir(typeDef *content.ContentTypeDef) string {
	if contentTypeSupports(typeDef, "sort_order") {
		return "ASC"
	}
	return "DESC"
}

func archiveQueryTaxonomyFilter(c *gin.Context, typeDef *content.ContentTypeDef) (string, string) {
	if c == nil || typeDef == nil {
		return "", ""
	}
	for _, taxName := range typeDef.Taxonomies {
		if term := strings.TrimSpace(c.Query(taxName)); term != "" {
			return taxName, term
		}
	}
	return "", ""
}

const maxArchiveSearchRunes = 100

// archiveSearchQuery normalizes the public archive search input before it is
// passed to the parameterized content query. The rune limit bounds database
// work while preserving complete UTF-8 characters for multilingual searches.
func archiveSearchQuery(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	query := strings.TrimSpace(c.Query("q"))
	runes := []rune(query)
	if len(runes) > maxArchiveSearchRunes {
		query = strings.TrimSpace(string(runes[:maxArchiveSearchRunes]))
	}
	return query
}

// archivePageURL builds a path-style archive pagination URL while carrying the
// current request's filters (including q) forward. It also works on an existing
// /page/N URL and preserves language prefixes because it derives the base path
// from the request rather than a hardcoded content route.
func archivePageURL(c *gin.Context, page int) string {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return "/"
	}
	if page < 1 {
		page = 1
	}
	basePath := archiveBasePath(c.Request.URL.Path)
	pagePath := basePath
	if page > 1 {
		pagePath = strings.TrimRight(basePath, "/") + "/page/" + strconv.Itoa(page)
	}
	if pagePath == "" {
		pagePath = "/"
	}
	query := c.Request.URL.Query()
	if _, hasSearch := query["q"]; hasSearch {
		if normalizedSearch := archiveSearchQuery(c); normalizedSearch != "" {
			query.Set("q", normalizedSearch)
		} else {
			query.Del("q")
		}
	}
	// Older themes used ?page=N even though rewrite pagination is path-based.
	// Avoid carrying that stale value into canonical /page/N links.
	query.Del("page")
	if encoded := query.Encode(); encoded != "" {
		return pagePath + "?" + encoded
	}
	return pagePath
}

func archiveBasePath(path string) string {
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "/"
	}
	marker := strings.LastIndex(path, "/page/")
	if marker < 0 {
		return path
	}
	pagePart := path[marker+len("/page/"):]
	if page, err := strconv.Atoi(pagePart); err == nil && page > 0 {
		base := strings.TrimRight(path[:marker], "/")
		if base == "" {
			return "/"
		}
		return base
	}
	return path
}

// archivePageWindow bounds the number of page links a theme renders for large
// archives while keeping the current page near the middle of the window.
func archivePageWindow(page, totalPages int) []int {
	if totalPages < 1 {
		return nil
	}
	if page < 1 {
		page = 1
	} else if page > totalPages {
		page = totalPages
	}
	const windowSize = 7
	start := page - windowSize/2
	if start < 1 {
		start = 1
	}
	end := start + windowSize - 1
	if end > totalPages {
		end = totalPages
		start = end - windowSize + 1
		if start < 1 {
			start = 1
		}
	}
	pages := make([]int, 0, end-start+1)
	for current := start; current <= end; current++ {
		pages = append(pages, current)
	}
	return pages
}

func contentTypeSupports(typeDef *content.ContentTypeDef, feature string) bool {
	if typeDef == nil {
		return false
	}
	for _, support := range typeDef.Supports {
		if support == feature {
			return true
		}
	}
	return false
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// contentViews builds the template view of each item. Meta and taxonomy rows
// for the whole batch are loaded with one query each, so the number of queries
// does not grow with the number of items.
func (b *BaseTheme) contentViews(c *gin.Context, items []content.Content) []map[string]interface{} {
	views := make([]map[string]interface{}, len(items))
	if len(items) == 0 {
		return views
	}
	ids := make([]uint, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	metas, err := b.App.ContentRepo().MetaForIDs(content.RequestContext(c), ids)
	if err != nil {
		logger.Warn("BaseTheme: loading content meta failed", "error", err)
	}
	terms := b.contentTermViews(c, items, ids)
	for i, item := range items {
		views[i] = b.buildContentView(item, metas[item.ID], terms[item.ID])
	}
	return views
}

func (b *BaseTheme) contentView(c *gin.Context, item content.Content) map[string]interface{} {
	return b.contentViews(c, []content.Content{item})[0]
}

// itemTermViews holds one item's taxonomy views: category and tag, which every
// view carries, plus each taxonomy the item's content type declares.
type itemTermViews struct {
	categories []map[string]interface{}
	tags       []map[string]interface{}
	declared   map[string][]map[string]interface{}
}

// contentTermViews loads the taxonomy rows of all items in one query. Without
// a taxonomy repository every item gets nil categories and tags, as before.
func (b *BaseTheme) contentTermViews(c *gin.Context, items []content.Content, ids []uint) map[uint]itemTermViews {
	result := make(map[uint]itemTermViews, len(items))
	repo := b.App.TaxonomyRepo()
	if repo == nil {
		return result
	}
	names := []string{"category", "tag"}
	declaredByType := map[string][]string{}
	registry := b.App.ContentRegistry()
	for _, item := range items {
		if _, seen := declaredByType[item.Type]; seen {
			continue
		}
		var declared []string
		if registry != nil {
			if typeDef := registry.GetType(item.Type); typeDef != nil {
				declared = typeDef.Taxonomies
			}
		}
		declaredByType[item.Type] = declared
		for _, name := range declared {
			if !stringInList(names, name) {
				names = append(names, name)
			}
		}
	}
	rows, err := repo.ContentTaxonomiesForIDsContext(taxonomy.RequestContext(c), ids, names)
	if err != nil {
		logger.Warn("BaseTheme: loading content taxonomies failed", "error", err)
		rows = nil
	}
	for _, item := range items {
		views := itemTermViews{
			categories: []map[string]interface{}{},
			tags:       []map[string]interface{}{},
			declared:   map[string][]map[string]interface{}{},
		}
		for _, name := range declaredByType[item.Type] {
			views.declared[name] = []map[string]interface{}{}
		}
		for _, row := range rows[item.ID] {
			view := taxonomyView(c, b.App, row)
			switch row.Taxonomy {
			case "category":
				views.categories = append(views.categories, view)
			case "tag":
				views.tags = append(views.tags, view)
			}
			if list, ok := views.declared[row.Taxonomy]; ok {
				views.declared[row.Taxonomy] = append(list, view)
			}
		}
		result[item.ID] = views
	}
	return result
}

func (b *BaseTheme) buildContentView(item content.Content, meta map[string]string, terms itemTermViews) map[string]interface{} {
	categories, tags := terms.categories, terms.tags

	view := map[string]interface{}{
		"ID":          item.ID,
		"Type":        item.Type,
		"Status":      item.Status,
		"Title":       item.Title,
		"Slug":        item.Slug,
		"Content":     item.Content,
		"Description": item.Content,
		"Excerpt":     item.Excerpt,
		"ImageURL":    item.ImageURL,
		"AuthorID":    item.AuthorID,
		"ParentID":    item.ParentID,
		"SortOrder":   item.SortOrder,
		"PublishedAt": item.PublishedAt,
		"CreatedAt":   item.CreatedAt,
		"UpdatedAt":   item.UpdatedAt,
		"Meta":        meta,
		"Categories":  categories,
		"Tags":        tags,
		"Terms":       terms.declared,
	}
	if len(categories) > 0 {
		view["Category"] = categories[0]
	} else {
		view["Category"] = map[string]interface{}{}
	}
	if rw := b.App.RewriteEngine(); rw != nil {
		view["URL"] = rw.BuildURL(item.Type, item.Slug)
	}

	keys := make([]string, 0, len(meta))
	for key := range meta {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		val := meta[key]
		view[key] = val
		view[exportedKey(key)] = val
	}
	view["GalleryImages"] = splitCSV(meta["gallery_images"])

	return view
}

func (b *BaseTheme) taxonomyArchiveViews(c *gin.Context, items []content.Content) []map[string]interface{} {
	views := b.contentViews(c, items)
	for _, view := range views {
		contentType, _ := view["Type"].(string)
		slug, _ := view["Slug"].(string)
		view["ContentType"] = contentType
		view["TypeLabel"] = contentType
		if typeDef := b.App.ContentRegistry().GetType(contentType); typeDef != nil {
			view["TypeLabel"] = LocalizedContentTypeLabel(c, b.App.I18nManager(), typeDef)
		}
		if rw := b.App.RewriteEngine(); rw != nil {
			view["DetailURL"] = rw.BuildURL(contentType, slug)
		}
	}
	return views
}

func (b *BaseTheme) relatedContentViews(c *gin.Context, contentType string, excludeID uint, limit int) []map[string]interface{} {
	if limit <= 0 {
		return nil
	}
	items, err := content.NewQuery(content.ScopedDB(c, b.App.Database())).
		Type(contentType).
		Published().
		OrderBy("published_at", "DESC").
		Limit(limit + 1).
		Get()
	if err != nil {
		return nil
	}
	filtered := make([]content.Content, 0, limit)
	for _, item := range items {
		if item.ID == excludeID {
			continue
		}
		filtered = append(filtered, item)
		if len(filtered) == limit {
			break
		}
	}
	return b.contentViews(c, filtered)
}

func (b *BaseTheme) recentPostViews(c *gin.Context, limit int) []map[string]interface{} {
	if limit <= 0 || b.App == nil || b.App.Database() == nil {
		return nil
	}
	items, err := content.NewQuery(content.ScopedDB(c, b.App.Database())).
		Type("post").
		Published().
		OrderBy("published_at", "DESC").
		Limit(limit).
		Get()
	if err != nil {
		return nil
	}
	return b.contentViews(c, items)
}

func taxonomyViews(c *gin.Context, app App, items []taxonomy.Taxonomy) []map[string]interface{} {
	views := make([]map[string]interface{}, len(items))
	for i, item := range items {
		views[i] = taxonomyView(c, app, item)
	}
	return views
}

func taxonomyView(c *gin.Context, app App, item taxonomy.Taxonomy) map[string]interface{} {
	url := rewrite.BuildTaxonomyURL(item.Taxonomy, item.Term.Slug)
	if app != nil && app.I18nManager() != nil {
		url = LanguagePrefixURL(c, app.I18nManager(), url)
	}
	return map[string]interface{}{
		"ID": item.ID, "Name": item.Term.Name, "Slug": item.Term.Slug,
		"Taxonomy": item.Taxonomy, "URL": url,
	}
}

func (b *BaseTheme) addArchiveTaxonomyData(c *gin.Context, data gin.H) {
	if b.App == nil || b.App.TaxonomyRepo() == nil {
		return
	}
	ctx := taxonomy.RequestContext(c)
	if cats, err := b.App.TaxonomyRepo().ListByTaxonomyContext(ctx, "category"); err == nil {
		data["Categories"] = taxonomyViews(c, b.App, cats)
	}
	if tags, err := b.App.TaxonomyRepo().ListByTaxonomyContext(ctx, "tag"); err == nil {
		data["Tags"] = taxonomyViews(c, b.App, tags)
	}
}

func singularAlias(contentType string) string {
	return exportedKey(contentType)
}

func pluralAlias(contentType string) string {
	return exportedKey(pluralName(contentType))
}

func pluralName(name string) string {
	if strings.HasSuffix(name, "y") && len(name) > 1 {
		prev := name[len(name)-2]
		if !strings.ContainsRune("aeiou", rune(prev)) {
			return strings.TrimSuffix(name, "y") + "ies"
		}
	}
	if strings.HasSuffix(name, "s") || strings.HasSuffix(name, "x") || strings.HasSuffix(name, "ch") || strings.HasSuffix(name, "sh") {
		return name + "es"
	}
	return name + "s"
}

func exportedKey(key string) string {
	var b strings.Builder
	upperNext := true
	for _, r := range key {
		if r == '_' || r == '-' || r == ' ' {
			upperNext = true
			continue
		}
		if upperNext {
			b.WriteRune(unicode.ToUpper(r))
			upperNext = false
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func splitCSV(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func addLegacyListAliases(data gin.H, items []map[string]interface{}) {
	// Compatibility for bundled themes that predate dynamic content rendering.
	// These aliases do not imply required content types; they all point to the
	// current archive result so old page templates can keep working while new
	// themes use Items or the type-derived alias.
	for _, key := range []string{"Products", "Services", "Showcases", "Posts", "Articles", "Updates", "Analyses", "MarketUpdates", "LatestAnalysis"} {
		if _, exists := data[key]; !exists {
			data[key] = items
		}
	}
}

func addLegacySingleAliases(data gin.H, item map[string]interface{}) {
	for _, key := range []string{"Product", "Service", "Showcase", "Post", "Article", "MarketUpdate", "Analysis"} {
		if _, exists := data[key]; !exists {
			data[key] = item
		}
	}
}

// ApplySiteOptionOverrides reconciles SEO metadata with admin-managed
// site options. SEOBuilder is constructed once at boot from cfg.Site.Name,
// so generated titles may contain the static config value. When the admin
// updates site_name at runtime, only the site-name portion should change:
// archive/content titles keep their page-specific prefix. Empty descriptions
// are filled from site_description so meta tags are never blank when an admin
// value is available. Exported so themes with their own custom render paths
// can reuse the same logic.
func ApplySiteOptionOverrides(app App, seo *rewrite.SEOMeta) {
	if app == nil {
		return
	}
	ApplySiteOptionOverridesFromOptions(app.OptionsStore(), app.SEOBuilder(), seo)
}

// ApplySiteOptionOverridesForRequest is the request-aware variant of
// ApplySiteOptionOverrides. It translates system site options such as
// site_name and site_description using the current request language before
// applying them to SEO metadata.
func ApplySiteOptionOverridesForRequest(c *gin.Context, app App, seo *rewrite.SEOMeta) {
	if app == nil {
		return
	}
	ApplySiteOptionOverridesFromOptionsForRequest(c, app.OptionsStore(), app.I18nManager(), app.SEOBuilder(), seo)
}

// ApplySiteOptionOverridesFromOptions applies runtime site options to SEO
// metadata. It is exported for themes with custom PageService render paths so
// they do not need to duplicate core SEO override logic.
func ApplySiteOptionOverridesFromOptions(opts interface{ Get(string) string }, builder *rewrite.SEOBuilder, seo *rewrite.SEOMeta) {
	if opts == nil || seo == nil {
		return
	}
	if name := strings.TrimSpace(opts.Get("site_name")); name != "" {
		seo.Title = replaceSEOTitleSiteName(seo.Title, builder.SiteName(), name)
		seo.OGTitle = replaceSEOTitleSiteName(seo.OGTitle, builder.SiteName(), name)
	}
	if seo.Description == "" {
		if d := opts.Get("site_description"); d != "" {
			seo.Description = d
			if seo.OGDescription == "" {
				seo.OGDescription = d
			}
		}
	}
	// site_icon: system setting always wins when non-empty; otherwise leaves
	// whatever the theme may have set, falling back to no favicon.
	if icon := strings.TrimSpace(opts.Get("site_icon")); icon != "" {
		seo.SiteIcon = icon
	}
}

// ApplySiteOptionOverridesFromOptionsForRequest applies runtime site options to
// SEO metadata after translating system site options for the current request.
func ApplySiteOptionOverridesFromOptionsForRequest(c *gin.Context, opts interface{ Get(string) string }, mgr *coreI18n.Manager, builder *rewrite.SEOBuilder, seo *rewrite.SEOMeta) {
	if seo == nil {
		return
	}
	seo.CanonicalURL = canonicalURLForRequest(c, mgr, seo.CanonicalURL)
	if opts == nil {
		return
	}

	rawName := strings.TrimSpace(opts.Get("site_name"))
	name := rawName
	if mgr != nil && c != nil {
		name = strings.TrimSpace(mgr.TranslateOption(c, "site_name", rawName))
	}
	if name != "" && builder != nil {
		seo.Title = replaceSEOTitleSiteName(seo.Title, builder.SiteName(), name)
		seo.OGTitle = replaceSEOTitleSiteName(seo.OGTitle, builder.SiteName(), name)
		if rawName != "" && rawName != builder.SiteName() {
			seo.Title = replaceSEOTitleSiteName(seo.Title, rawName, name)
			seo.OGTitle = replaceSEOTitleSiteName(seo.OGTitle, rawName, name)
		}
	}

	rawDesc := opts.Get("site_description")
	desc := rawDesc
	if mgr != nil && c != nil {
		desc = mgr.TranslateOption(c, "site_description", rawDesc)
	}
	if desc != "" {
		if seo.Description == "" || seo.Description == rawDesc {
			seo.Description = desc
		}
		if seo.OGDescription == "" || seo.OGDescription == rawDesc {
			seo.OGDescription = desc
		}
	}

	if icon := strings.TrimSpace(opts.Get("site_icon")); icon != "" {
		seo.SiteIcon = icon
	}
}

// LocalizedArchiveTitle returns the current-language presentation title for a
// content archive. Themes can set archive_title_key in theme.toml; otherwise
// core tries stable generic message IDs derived from rewrite/template/type
// names before falling back to the configured label_plural.
func LocalizedArchiveTitle(c *gin.Context, mgr *coreI18n.Manager, typeDef *content.ContentTypeDef) string {
	if typeDef == nil {
		return ""
	}
	fallback := typeDef.LabelPlural
	if fallback == "" {
		fallback = typeDef.Label
	}
	if mgr == nil || c == nil {
		return fallback
	}
	for _, key := range archiveTitleKeys(typeDef) {
		if key == "" {
			continue
		}
		if title := mgr.Translate(c, key); title != "" && title != key {
			return title
		}
	}
	return fallback
}

// LocalizedContentTypeLabel returns the current-language singular display label
// for a content type. Theme locale files can provide content_type.<name>; when
// absent, the registry label remains the source of truth.
func LocalizedContentTypeLabel(c *gin.Context, mgr *coreI18n.Manager, typeDef *content.ContentTypeDef) string {
	if typeDef == nil {
		return ""
	}
	fallback := typeDef.Label
	if fallback == "" {
		fallback = typeDef.Name
	}
	if mgr == nil || c == nil || typeDef.Name == "" {
		return fallback
	}
	key := "content_type." + typeDef.Name
	label := mgr.Translate(c, key)
	if label != "" && label != key {
		return label
	}
	return fallback
}

func archiveTitleKeys(typeDef *content.ContentTypeDef) []string {
	keys := []string{typeDef.ArchiveTitleKey}
	if slug := normalizeMessageKeyPart(typeDef.Rewrite.Slug); slug != "" {
		keys = append(keys, "page_title_"+slug)
	}
	if tmpl := normalizeMessageKeyPart(typeDef.Templates.Archive); tmpl != "" {
		keys = append(keys, "page_title_"+tmpl)
	}
	if name := normalizeMessageKeyPart(typeDef.Name); name != "" {
		keys = append(keys, "page_title_"+name)
	}
	return keys
}

func normalizeMessageKeyPart(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	var b strings.Builder
	lastUnderscore := false
	for _, r := range s {
		isWord := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isWord {
			b.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func replaceSEOTitleSiteName(title, oldName, newName string) string {
	title = strings.TrimSpace(title)
	oldName = strings.TrimSpace(oldName)
	newName = strings.TrimSpace(newName)
	if title == "" || oldName == "" || newName == "" {
		return title
	}
	if title == oldName {
		return newName
	}
	for _, sep := range []string{" | ", " - "} {
		suffix := sep + oldName
		if strings.HasSuffix(title, suffix) {
			pageTitle := strings.TrimSpace(strings.TrimSuffix(title, suffix))
			if pageTitle == "" {
				return newName
			}
			return pageTitle + sep + newName
		}
	}
	return title
}

// ApplyContentMetaSEO runs the SEOContentMeta filter so plugins can override
// fields on a content single-page SEOMeta from per-content meta values
// (e.g. seo-extras reads seo_title / seo_description / seo_image / seo_robots
// from gp_content_meta and patches the meta accordingly). Loads content meta
// once and forwards both the item and the meta map to the filter. No-op when
// no plugin registers the filter, so default behavior is unchanged.
//
// Signature takes the hook bus and content repository directly (rather than
// the App interface) so themes with custom render paths can call it without
// implementing App — e.g. modern-company's PageService just stores these two
// references alongside its other engine handles.
func ApplyContentMetaSEO(hookBus *hook.Bus, contentRepo *content.Repository, seo *rewrite.SEOMeta, item *content.Content) {
	if hookBus == nil || seo == nil || item == nil {
		return
	}
	var metaMap map[string]string
	if contentRepo != nil {
		metaMap, _ = contentRepo.GetMeta(item.ID)
	}
	result := hookBus.ApplyFilter(hook.SEOContentMeta, *seo, item, metaMap)
	if updated, ok := result.(rewrite.SEOMeta); ok {
		*seo = updated
	}
}

func isLanguagePrefixableURL(raw string) bool {
	u := strings.TrimSpace(raw)
	if u == "" || strings.HasPrefix(u, "#") || strings.HasPrefix(u, "?") || strings.HasPrefix(u, "//") {
		return false
	}
	parsed, err := url.Parse(u)
	if err == nil && parsed.Scheme != "" {
		return false
	}
	return true
}

// LanguagePrefixURL prepends the active non-default request language to a
// local URL. It is shared by templates and theme-owned redirects so both emit
// the same multilingual URL shape.
func LanguagePrefixURL(c *gin.Context, mgr *coreI18n.Manager, path string) string {
	if path == "" || mgr == nil || !isLanguagePrefixableURL(path) {
		return path
	}
	defLang := mgr.DefaultLang()
	lang := defLang
	if c != nil {
		if v, ok := c.Get(coreI18n.CtxKeyLang); ok {
			if s, ok := v.(string); ok && s != "" {
				lang = s
			}
		}
	}
	if lang == defLang {
		return path
	}
	if path[0] != '/' {
		path = "/" + path
	}
	if path == "/" {
		return "/" + lang + "/"
	}
	if path == "/"+lang || strings.HasPrefix(path, "/"+lang+"/") {
		return path
	}
	return "/" + lang + path
}

func canonicalURLForRequest(c *gin.Context, mgr *coreI18n.Manager, raw string) string {
	if raw == "" || mgr == nil {
		return raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	prefixed := LanguagePrefixURL(c, mgr, parsed.Path)
	if prefixed == parsed.Path {
		return raw
	}
	parsed.Path = prefixed
	return parsed.String()
}
