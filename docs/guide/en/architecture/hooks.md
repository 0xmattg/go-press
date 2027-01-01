# Hook System

GoPress hooks are the Go equivalent of WordPress `do_action` and
`apply_filters`. They are the primary way plugins and themes extend core without
importing one another.

## API

```go
// Action: side effects only.
e.Hooks.AddAction(name, fn, priority) hook.Handle
e.Hooks.RemoveAction(handle)
e.Hooks.DoAction(ctx, name, args...)

// Filter: transform one value through an ordered chain.
e.Hooks.AddFilter(name, fn, priority) hook.Handle
e.Hooks.RemoveFilter(handle)
e.Hooks.ApplyFilter(name, value, args...) interface{}
```

Lower priority numbers run first. Every registration returns a `hook.Handle`;
plugins must retain those handles and remove them during `Deactivate` so runtime
disable is complete.

Hook names and payloads are public contracts. Keep payloads stable and generic;
do not expose a theme-private struct or provider SDK type to the other side. A
filter with no subscribers must return its input unchanged, and an action with
no subscribers must have no effect.

## Engine Lifecycle Hooks

| Hook | Timing | Arguments |
|---|---|---|
| `engine.init` | After bootstrap completes. | `*core.Engine` |
| `middleware.early` | Before page-cache middleware. | `*gin.Engine` |
| `routes.register` | After admin routes and before the frontend catch-all. | `*gin.Engine` |
| `options.bulk_updated` | After admin saves options in bulk. | None |
| `engine.shutdown` | During shutdown, after HTTP requests drain and before plugin `Stop` and worker shutdown. | None (`ctx` carries the shutdown deadline) |

## Language Prefix

`url.language_prefix` (`hook.URLLanguagePrefix`) lets a plugin that provides
languages tell core whether the first path segment of a request is a language
prefix, such as `zh` in `/zh/cart`. The filter value is a `bool`, initially
`false`; `args[0]` is the segment (`string`). Return `true` to claim it.

```go
e.Hooks.AddFilter(hook.URLLanguagePrefix, func(value interface{}, args ...interface{}) interface{} {
    if len(args) > 0 && args[0] == "zh" {
        return true
    }
    return value
}, 10)
```

- Core takes a claimed prefix off **before** Gin chooses a route. Core and
  plugins register `/cart` once and `/zh/cart` works; do not register a copy per
  language.
- Read the language of a request with `i18n.URLLanguage(c.Request)`.
  `i18n.URLLanguagePrefix(c.Request)` returns the prefix, such as `/zh`.
  Handlers, and middleware after the redirect rules, see `c.Request.URL.Path`
  without the prefix.
- Links, form actions, and redirects must add the prefix themselves: use
  `langPrefixURL` in templates, and put the result of `i18n.URLLanguagePrefix`
  in front of the path in Go code.
- `/admin`, `/api`, `/auth`, `/static`, `/swagger`, `/health`, `/readyz`,
  `/sitemap.xml`, `/robots.txt`, `/llms.txt`, and `/favicon.ico` have a single
  address. They take no prefix, and core does not run the filter for them.
- The filter runs on every other request, so do not query the database in it.

If you write your own entry point, give `engine.Handler()` to the HTTP server
instead of `engine.Router`. Otherwise the prefix is not removed before routing.

## Theme Template Slots

Plugins contribute local frontend HTML through semantic slots declared by the
theme:

| Hook | Go constant | Location and typical use |
|---|---|---|
| `header.nav.after` | `hook.ThemeHeaderNavAfter` | End of the primary navigation list; language switchers or account menus. |
| `theme.head.end` | `hook.ThemeHeadEnd` | Before `</head>`; verification meta, analytics, preconnect, or CSS. |
| `theme.body.open` | `hook.ThemeBodyOpen` | Immediately after `<body>`; noscript tags, bootstrap code, or banners. |
| `theme.footer.end` | `hook.ThemeFooterEnd` | Before `</body>` after theme scripts; deferred scripts or widgets. |

```gotemplate
<ul class="nav-menu">
  {{$homeURL := langPrefixURL .Ctx "/"}}
  <li><a href="{{$homeURL}}" class="{{if isMenuURLActive .Ctx $homeURL}}active{{end}}">{{T .Ctx "nav_home"}}</a></li>
  {{renderHook "header.nav.after" .}}
</ul>
```

Global slots belong in the base layout and should appear exactly once:

```gotemplate
<head>
  ...
  {{renderHook "theme.head.end" .}}
</head>
<body>
  {{renderHook "theme.body.open" .}}
  ...
  {{renderHook "theme.footer.end" .}}
</body>
```

See [Theme Frontend Slots](../themes/overview.md#frontend-extension-slots).

## Account Actions

`user.account_actions` (`hook.UserAccountActions`) lets a plugin add entries to
a signed-in member's own account page, for example the way into a member area
it provides. Plugins supply data; the theme draws it, so a plugin never depends
on a theme's markup and a theme never checks which plugins are active.

- Filter value: `[]user.AccountAction`; `args[0]` is the request's `*gin.Context`.
- Append entries for the current user only, with text already translated.
- Fields: `ID`, `Title`, `Text`, `Label` (button text), `URL` (a path on this
  site starting with `/`), `Badge` (short status, optional), `Tone` (`""`,
  `info`, `success` or `warning`) and `Order` (lower first).

```go
e.Hooks.AddFilter(hook.UserAccountActions, func(value interface{}, args ...interface{}) interface{} {
    list, _ := value.([]user.AccountAction)
    c, _ := args[0].(*gin.Context)
    // Look at user.CurrentUser(c) and decide what to offer.
    return append(list, user.AccountAction{
        ID: "orders", Title: "Your orders", Text: "Track and download what you bought.",
        Label: "View orders", URL: "/account/orders", Order: 20,
    })
}, 10)
```

Themes render the list on their account page with `accountActions`, which
returns nothing for visitors who are not signed in, drops entries without a
title or label or whose URL is not a path on this site, sorts by `Order` and
keeps at most six:

```gotemplate
{{with accountActions .Ctx}}
<div class="account-actions">
  {{range .}}
  <article id="action-{{.ID}}">
    {{if .Badge}}<span class="badge badge-{{.Tone}}">{{.Badge}}</span>{{end}}
    <h3>{{.Title}}</h3>
    {{if .Text}}<p>{{.Text}}</p>{{end}}
    <a href="{{.URL}}">{{.Label}}</a>
  </article>
  {{end}}
</div>
{{end}}
```

## Public Badges

`user.public_badges` (`hook.UserPublicBadges`) lets a plugin give members a
short public mark shown next to their name, for example "GoPress developer"
or "Verified seller". As with account actions, plugins supply data and the
theme draws it.

- Filter value: `[]user.PublicBadge`; `args[0]` is the member's user ID
  (`uint`) and `args[1]` the request's `*gin.Context`, for translating labels.
- Append badges for that member only, and only what may be shown publicly.
- Fields: `Source` (your plugin's slug), `Key` (the badge within your plugin,
  for example `developer`; `Source` and `Key` use lowercase letters, digits
  and hyphens), `Label` (plain text, already translated), `URL` (optional,
  a path on this site starting with `/`) and `Level` (`official`, `verified`
  or `info`).

```go
e.Hooks.AddFilter(hook.UserPublicBadges, func(value interface{}, args ...interface{}) interface{} {
    list, _ := value.([]user.PublicBadge)
    userID, _ := args[0].(uint)
    if !isSeller(userID) {
        return list
    }
    return append(list, user.PublicBadge{
        Source: "my-shop", Key: "seller", Label: "Verified seller",
        URL: "/sellers/" + strconv.FormatUint(uint64(userID), 10), Level: user.BadgeLevelVerified,
    })
}, 10)
```

Themes show the badges next to a name with `userBadges .Ctx <user ID>`. It
drops badges without a label or with a malformed `Source` or `Key`, clears a
URL that is not a path on this site, keeps one badge per `Source` and `Key`,
sorts by level (`official`, `verified`, `info`) and keeps at most three. It
asks the filter once per member and request, so a name that appears many
times on a page costs one lookup:

```gotemplate
<a href="/members/{{.Author.ID}}">{{.Author.DisplayName}}</a>
{{range userBadges $.Ctx .Author.ID}}
  {{if .URL}}<a class="badge badge-{{.Level}}" href="{{.URL}}">{{.Label}}</a>
  {{else}}<span class="badge badge-{{.Level}}">{{.Label}}</span>{{end}}
{{end}}
```

## Menu Hooks

| Hook | Go constant | Contract |
|---|---|---|
| `menu.location.resolve` | `hook.MenuLocationResolve` | Filter after location lookup. Value: `*menu.Menu`; args: `location string`. |
| `menu.deleted` | `hook.MenuDeleted` | Action after deletion. Args: `menuID uint`. |

Language-aware menu assignment is implemented through these generic hooks;
`core/menu` has no multilingual-specific branch.

## Admin Extension Hooks

| Hook | Go constant | Contract |
|---|---|---|
| `admin.content_list.tabs` | `admin.HookContentListTabs` | Filter list tabs. Value: `[]admin.ContentListTab`; args: `*gin.Context, typeName string`. |
| `admin.content.permalink_prefix` | `admin.HookContentPermalinkPrefix` | Filter an editor permalink prefix. Value: `string`; args: `*gin.Context, *content.Content`. |
| `admin.content_form.fields` | `hook.AdminContentFormFields` | Filter editor meta-box HTML. Value: `template.HTML`; args: `*content.Content, *content.ContentTypeDef`. |
| `admin.content.saved` | `hook.AdminContentSaved` | Action after the content row is saved. Args: `*gin.Context, *content.Content`. |
| `admin.notices` | `hook.AdminNotices` | Filter the notices shown at the top of every admin page. Value: `[]notice.Notice`; args: `*gin.Context, lang string`. |

See [Admin Extension Points](../admin/extension-points.md).

## Update Check Hook

| Hook | Go constant | Contract |
|---|---|---|
| `updatecheck.response` | `hook.UpdateCheckResponse` | Filter the answer of a plugin that serves update checks, before it is sent. Value: `updatecheck.Response`; args: `updatecheck.Request, *gin.Context`. Lets another plugin add a signed announcement bundle (`Notices`) or lower `TTLSeconds` without the two plugins knowing each other. |

## SEO Hooks

`seo.content.meta` (`hook.SEOContentMeta`) filters a single content page's
`rewrite.SEOMeta` before rendering. Its arguments are the content row and its
metadata map. The [SEO Extras plugin](../plugins/seo-extras.md) is the reference
implementation.

`seo.page.meta` (`hook.SEOPageMeta`) filters the metadata of the home page and
of content type archives. Its arguments are the `*gin.Context`, which is nil
outside a request, and the content type name, which is empty for the home page.
Taxonomy archives have their own filter, `seo.taxonomy.meta`
(`hook.SEOTaxonomyMeta`).

## Sitemap Transformers

```go
type TransformerHandle
handle := e.Sitemap.AddTransformer(fn)
e.Sitemap.RemoveTransformer(handle)
```

A transformer can add alternate-language links or derived URL entries. The
remove handle provides the same hot-disable guarantee as actions and filters.

## Extension Pattern

1. Core defines the data contract, hook name, and trigger point.
2. A plugin registers actions or filters during activation and saves handles.
3. With no plugin, filters pass values through and actions have no side effects.
4. Deactivation removes every handle and any symmetric transformer registration.

This pattern keeps core complete on its own while allowing features to be
composed without theme/plugin cross-dependencies.
