# Engine Core

The GoPress engine is the runtime container for the CMS. It wires storage,
content repositories, rewrite rules, SEO rendering, hooks, cache, workers,
admin and API routes, installer routes, and the active frontend theme.

## Main Modules

| Module | Responsibility |
|---|---|
| `core/engine.go` | Engine lifecycle, shutdown, and the shared `App` capability surface. |
| `core/router.go` | HTTP routing: removes the language prefix, applies global middleware, serves framework and plugin routes, and hands every other path to the active theme. |
| `core/bootstrap.go` | One-call build and bootstrap orchestration. |
| `core/migrate.go` | Core's migration module (AutoMigrate baseline plus versioned steps) and plugin migration hooks. |
| `core/extension/` | Metadata of installed extension packages (`ext_packages`, `ext_site`): versions, current version, status, the site generation, and the cached market catalog. Fetches and verifies the signed market catalog and applies its revocation list to installed packages. |
| `core/migrate/` | Versioned migration runner: per-site record table, advisory lock, blocking and online steps. |
| `core/seeder.go` | Declarative TOML demo-data import. |
| `core/themes.go` | Theme registry and factory lookup. |
| `core/plugins.go` | Plugin registry and activation lifecycle. |
| `core/table_registry.go` | Tracks core-, plugin-, and theme-owned tables. |

## Content System

- **Unified model** — `Content`, `ContentMeta`, and the `ContentType` registry
  drive every editorial type.
- **Core content types and taxonomies** — `post`, `page`, and
  `contact_message` are core content types; `category` and `tag` are core
  taxonomies. All survive theme switches.
- **Theme types** — themes declare custom types in `theme.toml` under
  `[[content_types]]`; core registers them when the theme is activated.
- **Theme activation** — switching themes or toggling a plugin builds the next
  runtime state on the side (content registry, menu locations, translatable
  setting keys, public submission grants, theme locales) and swaps it in only
  when everything succeeded. Requests never see an empty registry, and a theme
  whose configuration fails to load or whose `Setup` panics leaves the current
  theme fully in place.
- **Theme fallback** — at startup core activates the `active_theme` option, else
  `[site] theme`. If that theme is missing or fails to activate, core tries
  `[site] theme` and then every available theme in slug order, logs an error,
  and shows a banner in the admin; `active_theme` is not rewritten, so the saved
  theme is used again once it loads. Required plugins are not auto-enabled for a
  fallback theme. A theme whose factory fails is skipped and listed on the admin
  Themes page instead of stopping the site.
- **Public submissions** — a theme-defined type can declare a
  `public_submission` policy. Core then exposes a generic owner-scoped write
  service and temporary type-specific RBAC grants while the theme is active;
  routes and UI remain theme-owned. See
  [Public Content Submission](public-content-submission.md).
- **Registry-driven behavior** — one `ContentTypeDef` controls admin navigation,
  CRUD forms, REST exposure, rewrites, sitemap entries, taxonomy archives, and
  BaseTheme archive/detail rendering. `rewrite_slug` defines public URLs, while
  `templates = { archive = "...", single = "..." }` can map a type to a
  different visual page bundle.
- **Fluent queries** — themes can query through the shared builder, for example
  `ContentQuery.Type("product").Published().Taxonomy("category", "hepa").Paginate(1, 20)`.
- **Public visibility** — `Published()` keeps rows that are published and whose
  `published_at` is empty or has passed; `Content.IsPublic(now)` is the same
  rule for one row. Archives, BaseTheme detail pages, the REST API, and the
  template data functions all apply it, so scheduled content stays hidden until
  its publish time. Templates read other content through the bounded data
  functions `contentList`, `contentBySlug`, and `taxonomyTerms`; see
  [Creating Themes](../themes/creating-themes.md#read-only-data-functions).
- **Taxonomies** — hierarchical categories and flat tags support many-to-many
  relationships and automatic counts. A theme attaches them to a content type
  with `taxonomies = ["category", "tag"]`.
- **Taxonomy request scopes** — `taxonomy.Scope`, `AddScope`, `WithScope`, and
  `RequestContext` let an extension constrain term lists, trees, detail lookup,
  reference counts, and content relationships without core interpreting the
  scope key. With no scope, legacy single-language behavior is unchanged.
- **Safe taxonomy commands** — one transactional `taxonomy.CommandService`
  validates registered types, scoped slug uniqueness, hierarchical parents,
  submitted relationship IDs, and mutation boundaries. This prevents a scoped
  admin or API request from selecting or mutating an out-of-scope term.
- **Canonical term archives** — `/category/{slug}` and `/tag/{slug}` aggregate
  registered content types. Type badges use the active theme's
  `content_type.<name>` locale key and fall back to the registry label.
- **Safe filtering** — taxonomy archives ignore content types no longer
  registered by the active theme. Dynamic content archives accept taxonomy
  query parameters only for taxonomies declared on that type; indexable term
  links should use the canonical term archive URLs instead.

Names such as `product`, `service`, and `showcase` are conventions used by some
themes, not core requirements. A theme can declare `module`, `project`,
`case_study`, or any other type and receive the same framework behavior.

Core does not contain language-specific taxonomy branches. The bundled
multilingual plugin composes the generic scope, command-observer, admin-tab,
SEO-filter, and sitemap-transformer contracts to provide independently
translated Category and Tag identities. See [Content and Taxonomy Scope
APIs](content-scope.md) and the [Multilingual Plugin](../plugins/multilang.md).

## Hook Event Bus

`AddAction`, `DoAction`, `AddFilter`, and `ApplyFilter` provide ordered extension
points throughout the engine lifecycle. Themes expose semantic frontend slots
with `{{renderHook "slot.name" .}}`. Every registration returns a handle so a
plugin can remove its actions and filters during runtime deactivation. See the
[Hook System](hooks.md).

## Multi-level Cache

- **L1 memory + optional L2 Redis** — cache keys include the language dimension,
  and missing Redis degrades safely to the in-process cache.
- **Site namespaces** — Redis keys are isolated as `gopress:<namespace>:`, so
  sites sharing one Redis database neither read nor clear each other's entries.
- **Tag invalidation** — related entries can be invalidated in batches.
- **Full-page cache** — middleware can return a complete cached HTML response
  before theme rendering.

See [Caching and i18n](caching-and-i18n.md).

## Asynchronous Work

`Workers` (`worker.Pool`) is a bounded goroutine pool, and `Sched`
(`worker.Scheduler`) dispatches fixed-interval jobs into it, for background work
that should not block page rendering:

- **Best effort, not a durable queue** — when the queue is full a task runs
  inline on the caller's goroutine; tasks still queued when the shutdown
  deadline expires are dropped. Side effects that must be delivered reliably
  should not depend on the in-memory queue alone.
- **Panic isolation** — a panicking task is recovered and logged as an error; it
  cannot terminate the process or its worker.
- **Shutdown semantics** — once shutdown starts, `Submit` / `SubmitFunc` return
  `worker.ErrPoolClosed` and accept no new work; queued tasks finish within the
  deadline.
- **Runtime registration** — `Sched.AddJob(name, interval, fn)` returns a
  `worker.JobHandle`. On a running scheduler the job starts ticking immediately,
  and `Sched.RemoveJob(handle)` stops and removes it, which suits plugins that
  register on activation and remove on deactivation. `Stop` is idempotent and
  waits for scheduler goroutines to exit.

## Agent Capability Layer

`core/agent` provides a protocol-neutral boundary for MCP, future adapters, and
reviewed plugin-contributed tools:

- The Registry stores tools with restricted JSON input/output schemas, risk,
  permissions, timeouts, and concurrency bounds; registration returns a
  revocable handle.
- Credentials bind a high-entropy token digest to a user or service account,
  scopes, audience, expiry, and revocation. The Executor reloads the current
  principal and role before every call.
- Authorization is `token scope AND Core RBAC AND ownership`, with a separate
  `read_only` or `safe_write` site policy and individual write-tool switches.
- Writes require idempotency keys. Resource mutations and transitions use
  `expected_updated_at` optimistic locking; publish and trash also require
  explicit confirmation.
- The Executor wraps every handler with schema validation, authorization,
  policy, bounded execution, result validation, idempotency, and mandatory
  audit.

Core currently supplies generic site, content-type, content, taxonomy, and
media read tools plus draft, update, publish, trash, restore, and media metadata
writes. Network transport stays outside Core; the disabled-by-default official
plugin provides MCP adaptation. See the
[Agent and MCP Architecture](../agent/architecture.md) for the layered design
and the [GoPress MCP Plugin](../plugins/gopress-mcp.md) for connection setup.

## Users and Permissions

Core owns users, JWT and public sessions, roles, capabilities, and audit logs.
Protected handlers must check a concrete `resource.action` permission, not only
whether a session exists. Themes and identity plugins use core's provider-neutral
public-auth contracts instead of creating their own user or session stores.
Disabling an account is effective on the next request for both admin tokens and
public sessions. Theme-derived public-submission grants are tracked by handle
and revoked on theme changes without removing capabilities that existed before
the theme was activated.

## Media

The media service handles uploads, metadata, responsive variants, optional WebP
generation, and the admin media library. Frontend themes consume variants through
the shared responsive-image helpers rather than querying media tables directly.

## Menus

Themes declare named locations such as `header` and `footer`. Core stores menus,
builds nested item trees, resolves content-linked URLs through the rewrite
registry, and exposes location-resolution hooks for language-aware assignment.

## Global Options

The options repository stores site settings, theme settings, plugin settings,
and the active theme/plugin state. Components may register translatable option
keys; runtime code reads them through core option and i18n helpers.

## Internationalization

The core i18n manager loads core, theme, and plugin locale files and exposes the
`T` template helper. Optional database translations can override UI strings,
theme options, and site settings without introducing direct theme/plugin
dependencies. Messages are kept in theme, extension, and override layers and
every change publishes a new immutable snapshot, so a theme switch leaves no
stale text behind. See [Caching and i18n](caching-and-i18n.md).

## Demo Data

Themes can expose a TOML seed path through `DemoDataProvider`. The importer
creates content, metadata, taxonomy relationships, and referenced media while
tracking whether a theme's demo data has already been imported.

## Database Prefixes

All tables use the configured site prefix. Core, plugin, and theme table helpers
also encode ownership, allowing multiple GoPress instances to share one
PostgreSQL database safely. See [Database Prefixes](../reference/database-prefix.md).

## Runtime Boundaries

GoPress keeps these dependencies explicit:

- Core owns shared services, data models, authorization, and extension contracts.
- Themes depend on core contracts and own presentation; they do not import plugins.
- Plugins depend on core contracts and contribute behavior through hooks,
  providers, middleware, routes, and settings pages; they do not import themes.
- A theme may declare a module-level plugin requirement in `theme.toml`, but its
  runtime implementation still communicates only through generic core APIs.
