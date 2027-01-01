// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package hook

// This file is the central registry of public GoPress extension point names.
//
// Keep hook names here when they are part of the framework contract and are
// expected to be used by plugins, themes, or core subsystems outside the package
// that fires them. Centralizing these constants makes it easier to discover the
// currently supported extension points and avoids string drift in Go code.
//
// Naming convention:
//   - The Go constant name starts with the owning domain: Theme*, Menu*, Admin*,
//     Content*, etc.
//   - The string value stays dot-delimited and stable for templates/config/docs:
//     "domain.area.event".
//   - Templates still call renderHook with the string value, for example
//     {{renderHook "header.nav.after" .}}. Go code should prefer the constant,
//     for example e.Hooks.AddFilter(hook.ThemeHeaderNavAfter, fn, 10).

// Theme template hook slots are rendered from front-end templates through the
// renderHook template function. Plugins can contribute HTML to these slots by
// registering a filter with the same hook name.
const (
	// ThemeHeaderNavAfter is emitted by themes at the end of the primary
	// navigation list. The filter value is template.HTML initialized to empty;
	// args[0] is the current page template data. Implementations should return
	// markup that matches the surrounding nav semantics, typically a <li>.
	ThemeHeaderNavAfter = "header.nav.after"

	// ThemeHeadEnd is emitted by themes immediately before the closing </head>
	// tag. The filter value is template.HTML initialized to empty; args[0] is
	// the current page template data. Use it to inject analytics scripts,
	// verification meta tags, or other <head>-scoped markup. Plugin-friendly
	// themes are expected to declare this slot once in their base layout so
	// any plugin (analytics, GTM, custom snippets, etc.) can target it.
	ThemeHeadEnd = "theme.head.end"

	// ThemeBodyOpen is emitted by themes immediately after the opening <body>
	// tag and before any visible content. The filter value is template.HTML
	// initialized to empty; args[0] is the current page template data. Typical
	// use: GTM noscript iframe, sitewide notice bars, A/B test bootstraps.
	ThemeBodyOpen = "theme.body.open"

	// ThemeFooterEnd is emitted by themes immediately before the closing
	// </body> tag, after all theme scripts. The filter value is template.HTML
	// initialized to empty; args[0] is the current page template data. Typical
	// use: deferred analytics, chat widgets, late-loading third-party scripts.
	ThemeFooterEnd = "theme.footer.end"

	// FrontendCSP filters the sources added to the Content-Security-Policy
	// of front-end responses while a theme package is active. The filter
	// value is core.CSPSources; args[0] is the request's *gin.Context.
	// Append the sources the plugin needs on that request, for example a
	// payment SDK's script host on the payment page. For the same path and
	// plugin settings, return the same sources: cached pages reuse the
	// body, and the policy is added anew on every response. Sources that
	// would weaken the script protection are dropped. Not called while a
	// theme built into GoPress is active.
	FrontendCSP = "frontend.csp"
)

// User hooks let extensions add to a member's own account page, and to how
// members appear to others, without the theme knowing which extension is
// active.
const (
	// UserAccountActions filters the entries a signed-in member sees on
	// their own account page, such as the way into a member area. The filter
	// value is []user.AccountAction; args[0] is the request's *gin.Context.
	// Append entries for the current user only, with text translated for
	// the request. Themes render them through the accountActions template
	// function, which calls the filter only for signed-in members, drops
	// entries without a title or label or whose URL is not a path on this
	// site, sorts by Order and keeps at most user.MaxAccountActions. The
	// theme owns the markup; an extension never returns HTML here.
	UserAccountActions = "user.account_actions"

	// UserPublicBadges filters the public badges shown next to a member's
	// name, such as "GoPress developer". The filter value is
	// []user.PublicBadge; args[0] is the member's user ID (uint) and args[1]
	// the request's *gin.Context, for translating labels. Append badges for
	// that member only, with Source set to the extension's own slug. Themes
	// render them through the userBadges template function, which drops
	// badges without a label or with a malformed Source or Key, clears URLs
	// that are not paths on this site, sorts by level and keeps at most
	// user.MaxPublicBadges. It asks the filter once per member and request.
	// The theme owns the markup; an extension never returns HTML here.
	UserPublicBadges = "user.public_badges"
)

// URL hooks take part in how core reads the address of a request.
const (
	// URLLanguagePrefix asks whether the first path segment of a request is
	// the prefix of one of the site's languages, as in /zh/cart. The filter
	// value is a bool, initially false; args[0] is the segment (string).
	// Return true to claim it. Core then routes the request by the rest of
	// the path, so pages registered by core and plugins exist in every
	// language, and records the prefix: read it with i18n.URLLanguage. Core
	// never asks for addresses that have a single language, such as /admin
	// and /api. The filter runs before routing on every other request.
	URLLanguagePrefix = "url.language_prefix"
)

// Menu hooks are fired by core/menu while resolving or mutating menus. They are
// intentionally feature-neutral: a plugin may use them for translations,
// permissions, A/B navigation, cleanup, or other menu-related behavior without
// core/menu knowing about that plugin.
const (
	// MenuLocationResolve filters the menu returned for a registered location
	// after the default menu has been found and before it is returned to the
	// caller. The filter value is *menu.Menu; args[0] is the location string.
	MenuLocationResolve = "menu.location.resolve"

	// MenuDeleted fires after a menu row and its items are deleted. args[0] is
	// the deleted menu ID (uint). Plugins use it to clean up their own related
	// records.
	MenuDeleted = "menu.deleted"
)

// Option hooks fire after option/setting writes. They let plugins invalidate
// derived state (caches, i18n bundles, search indexes) without core/admin
// knowing which plugins care.
const (
	// OptionsBulkUpdated fires once after the admin saves a batch of options
	// (site settings, theme settings, plugin settings). It carries no arguments
	// — subscribers should re-read whatever they derive from Options.All().
	OptionsBulkUpdated = "options.bulk_updated"
)

// Admin content edit hooks let plugins inject custom fields into the content
// edit form (meta boxes) and react to saves without core knowing which fields
// each plugin owns. Pattern mirrors WordPress's add_meta_box / save_post.
const (
	// ContentCreated fires after a content row and any caller-provided meta
	// have been persisted. Args: (*content.Content, map[string]string meta).
	// It is intentionally generic so notification services and plugins can
	// react to framework content events without themes knowing about them.
	ContentCreated       = "content.created"
	ContentUpdated       = "content.updated"
	ContentPublished     = "content.published"
	ContentTrashed       = "content.trashed"
	ContentRestored      = "content.restored"
	MediaMetadataUpdated = "media.metadata_updated"

	// AdminContentFormFields is rendered as an HTML slot inside the admin
	// content edit form, after the built-in meta fields and before taxonomy
	// pickers. Filter value is template.HTML (initially empty); args are
	// (*gin.Context, *content.Content, *content.ContentTypeDef). Plugins
	// return additional <div class="form-group">...</div> markup; multiple
	// plugins compose by appending to the existing template.HTML value.
	AdminContentFormFields = "admin.content_form.fields"

	// AdminContentSaved fires once after a content row and its built-in
	// meta fields are persisted. Args: (*gin.Context, *content.Content).
	// Plugins read their own fields via c.PostForm(...) and persist them
	// to plugin-owned storage. A callback that cannot persist its fields must
	// report the error with c.Error(err); the core handler then displays a
	// failure instead of redirecting with a false success notice. Lets plugins
	// own their data without modifying the core save handler.
	AdminContentSaved = "admin.content.saved"

	// SeedCompleted fires once after seed/demo data has been imported (both
	// first-run seeding and admin demo-data import). No args. Generic by design:
	// plugins that own satellite tables keyed off content (e.g. commerce's
	// product_data) listen here to derive their rows from the freshly seeded
	// content + meta, so seed files stay pure core content and never reference
	// plugin tables. Core fires it without knowing any plugin.
	SeedCompleted = "seed.completed"

	// ContentRegisterTypes fires during every theme activation, right after the
	// active theme's theme.toml content types are registered and before
	// Theme.Setup. Args: (*content.Registry), the registry being built for the
	// activation; it replaces the live registry only after activation
	// succeeds, so register into this argument, not into a registry pointer
	// kept from elsewhere. Plugins that contribute content
	// types (e.g. a commerce "product" type) must register them idempotently in
	// this action so they survive theme switches, which rebuild the registry
	// from core + active-theme definitions only. Plugins should also register
	// their types once immediately on Activate, since the initial theme
	// activation may run before the plugin loads.
	ContentRegisterTypes = "content.register_types"

	// AdminNavItems filters the admin left-nav item list before the System
	// section is appended. Filter value is []admin.AdminMenuItem; args[0] is the
	// current admin role and args[1] is the normalized admin UI language.
	// An active plugin appends its own section + items (e.g. a "Commerce"
	// module) so a first-class admin module can appear without core knowing the
	// plugin. Deactivating the plugin removes the filter and the nav entries.
	AdminNavItems = "admin.nav.items"

	// AdminNotices filters the notices shown as banners at the top of every
	// admin page. The filter value is []notice.Notice; args[0] is the
	// request's *gin.Context and args[1] the normalized admin UI language.
	// Append notices with text translated for that language; each needs a
	// Source (the plugin's slug) and an ID unique within it. The admin
	// normalizes them (notice.Normalize), shows each user those their role
	// may read and has not dismissed, and owns the markup. The filter runs
	// on every admin page, so keep it cheap. Deactivating the plugin
	// removes the filter and its notices.
	AdminNotices = "admin.notices"

	// TaxonomyCreated, TaxonomyUpdated, and TaxonomyDeleted fire after a
	// framework-owned taxonomy command commits. Args: (*taxonomy.Taxonomy).
	TaxonomyCreated = "taxonomy.created"
	TaxonomyUpdated = "taxonomy.updated"
	TaxonomyDeleted = "taxonomy.deleted"
)

// Update check hooks let extensions of an update service add to its
// answers without the services knowing each other.
const (
	// UpdateCheckResponse filters the answer an update service is about to
	// send. The filter value is updatecheck.Response; args[0] is the
	// updatecheck.Request and args[1] the request's *gin.Context. An
	// announcements service sets Notices to a bundle signed offline and may
	// lower TTLSeconds so sites check again sooner; it leaves the updates of
	// targets it does not own alone. Core does not answer update checks
	// itself: a plugin that does calls this filter before answering.
	UpdateCheckResponse = "updatecheck.response"
)

// Comment hooks expose the framework-owned comment lifecycle without coupling
// themes or plugins to the persistence implementation.
const (
	// CommentCreated fires after a comment has been validated and persisted.
	// Args: (*comment.Comment).
	CommentCreated = "comment.created"

	// CommentStatusChanged fires after moderation changes public visibility.
	// Args: (*comment.Comment, oldStatus string, newStatus string).
	CommentStatusChanged = "comment.status_changed"
)

// Mail hooks expose the framework mail pipeline. Plugins can adjust the
// message before transport, observe success/failure, or replace behavior at a
// higher layer without core depending on a concrete plugin.
const (
	// MailMessage filters the mail.Message immediately before sending.
	// Filter value is mail.Message.
	MailMessage = "mail.message"

	// MailBeforeSend fires before the transport attempts delivery.
	// Args: (mail.Message).
	MailBeforeSend = "mail.before_send"

	// MailSent fires after successful delivery. Args: (mail.Message).
	MailSent = "mail.sent"

	// MailFailed fires after failed delivery. Args: (mail.Message, error).
	MailFailed = "mail.failed"
)

// Notification hooks expose default framework notification rules.
const (
	// NotificationContactMessageRecipients filters []string recipients for a
	// new contact_message notification. Args: (*content.Content, map[string]string meta).
	NotificationContactMessageRecipients = "notification.contact_message.recipients"

	// NotificationContactMessageSubject filters the subject string.
	// Args: (*content.Content, map[string]string meta).
	NotificationContactMessageSubject = "notification.contact_message.subject"

	// NotificationContactMessageBody filters the plain-text body string.
	// Args: (*content.Content, map[string]string meta).
	NotificationContactMessageBody = "notification.contact_message.body"
)

// SEO hooks let plugins override per-page SEOMeta after core SEOBuilder runs.
// Pattern mirrors WordPress + Yoast SEO: plugin reads override values from
// content meta and patches the SEOMeta before the template renders it.
const (
	// SEOContentMeta filters a SEOMeta value built for a content single page.
	// Args: (*content.Content, map[string]string contentMeta). Plugins return
	// a modified SEOMeta (or the unchanged value). Fires for content detail
	// pages only; see SEOPageMeta for home and archives.
	SEOContentMeta = "seo.content.meta"

	// SEOPageMeta filters the SEOMeta value of the home page and of content
	// type archives. Args: (*gin.Context, string contentType); the content type
	// is "" for the home page. The context is nil outside a request.
	SEOPageMeta = "seo.page.meta"

	// SEOTaxonomyMeta filters metadata for one resolved taxonomy archive.
	// Args: (*gin.Context, *taxonomy.Taxonomy).
	SEOTaxonomyMeta = "seo.taxonomy.meta"
)
