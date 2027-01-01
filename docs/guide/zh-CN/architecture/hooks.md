# Hook 系统

GoPress 的 Hook 系统是 WordPress `do_action` / `apply_filters` 的 Go 等价物，是插件 / 主题与核心交互的主要通道。

## API

```go
// Action — 仅副作用，无返回值
e.Hooks.AddAction(name, fn, priority) hook.Handle
e.Hooks.RemoveAction(handle)
e.Hooks.DoAction(ctx, name, args...)

// Filter — 链式修改一个值
e.Hooks.AddFilter(name, fn, priority) hook.Handle
e.Hooks.RemoveFilter(handle)
e.Hooks.ApplyFilter(name, value, args...) interface{}
```

`priority` 数值越小越先执行。`AddAction` / `AddFilter` 返回的 `hook.Handle` 是热拔插的关键——插件 `Deactivate` 时按 handle 摘除，运行时即可完整下线。

Hook 名称和参数属于公开契约。新增 Hook 时应使用稳定、与业务实现无关的
payload；不要把主题私有 struct 或插件 SDK 类型暴露给另一侧。Filter 必须在
没有订阅者时原样返回输入值，Action 在没有订阅者时不产生副作用。

## 引擎生命周期 Hook

| Hook 名称 | 触发时机 | 参数 |
|-----------|---------|------|
| `engine.init` | Bootstrap 完成后 | `*core.Engine` |
| `middleware.early` | 页面缓存中间件之前 | `*gin.Engine` |
| `routes.register` | Admin 路由注册后、catch-all 之前 | `*gin.Engine` |
| `options.bulk_updated` | admin 批量保存设置后 | 无参 |
| `engine.shutdown` | 停机时，HTTP 请求排空之后、插件 `Stop` 与 Worker 关闭之前 | 无参（`ctx` 携带停机截止时间） |

## 语言前缀

`url.language_prefix`（`hook.URLLanguagePrefix`）让提供多语言的插件告诉 core：请求路径的第一段是不是语言前缀，例如 `/zh/cart` 里的 `zh`。Filter 的值是 `bool`，初始为 `false`，`args[0]` 是第一段路径（`string`），认领时返回 `true`。

```go
e.Hooks.AddFilter(hook.URLLanguagePrefix, func(value interface{}, args ...interface{}) interface{} {
    if len(args) > 0 && args[0] == "zh" {
        return true
    }
    return value
}, 10)
```

- 认领后，core 在 Gin 选择路由**之前**去掉前缀。core 和插件只需注册 `/cart`，`/zh/cart` 就能打开，不要再为每种语言各注册一遍。
- 请求里的语言用 `i18n.URLLanguage(c.Request)` 读取，`i18n.URLLanguagePrefix(c.Request)` 返回 `/zh` 这样的前缀。Handler 和重定向规则之后的中间件看到的 `c.Request.URL.Path` 不含前缀。
- 页面里的链接、表单地址和跳转地址要自己带上前缀：模板用 `langPrefixURL`，Go 代码把 `i18n.URLLanguagePrefix` 的结果加在路径前面。
- `/admin`、`/api`、`/auth`、`/static`、`/swagger`、`/health`、`/readyz`、`/sitemap.xml`、`/robots.txt`、`/llms.txt` 和 `/favicon.ico` 只有一个地址，不带语言前缀，core 不会为它们询问这个 Filter。
- 这个 Filter 在其余每个请求上都会执行，不要在里面查数据库。

自己编写启动入口时，请把 `engine.Handler()` 交给 HTTP 服务器，不要直接使用 `engine.Router`，否则语言前缀不会在选择路由之前去掉。

## 主题模板插槽

插件通过模板插槽向前台主题贡献局部 HTML，主题在语义位置声明插槽即可。

| Hook 名称 | Go 常量 | 用途 |
|---|---|---|
| `header.nav.after` | `hook.ThemeHeaderNavAfter` | 导航列表尾部插槽（多语言切换器、用户菜单等） |
| `theme.head.end` | `hook.ThemeHeadEnd` | `</head>` 前插槽（站点验证 meta、analytics 脚本、preconnect、第三方 CSS 等） |
| `theme.body.open` | `hook.ThemeBodyOpen` | `<body>` 后立即插槽（GTM noscript、A/B 测试 bootstrap、全站公告条等） |
| `theme.footer.end` | `hook.ThemeFooterEnd` | `</body>` 前插槽（延迟加载脚本、客服 widget、热力图、追踪脚本等） |

导航插槽声明语法：

```gotemplate
<ul class="nav-menu">
    {{$homeURL := langPrefixURL .Ctx "/"}}
    {{$aboutURL := langPrefixURL .Ctx "/about"}}
    <li><a href="{{$homeURL}}" class="{{if isMenuURLActive .Ctx $homeURL}}active{{end}}">{{T .Ctx "nav_home"}}</a></li>
    <li><a href="{{$aboutURL}}" class="{{if isMenuURLActive .Ctx $aboutURL}}active{{end}}">{{T .Ctx "nav_about"}}</a></li>
    {{renderHook "header.nav.after" .}}
</ul>
```

全局页面插槽应放在主题的基础布局里，并且每个位置只声明一次：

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

详见 [主题前台扩展插槽](../themes/overview.md)。

## 账户操作

`user.account_actions`（`hook.UserAccountActions`）让插件在已登录会员自己的账户页上加入口，例如进入插件提供的会员区。插件只提供数据，由主题负责画：插件不依赖主题的标记，主题也不判断启用了哪些插件。

- filter value：`[]user.AccountAction`；`args[0]` 是当前请求的 `*gin.Context`。
- 只为当前用户添加条目，文字按当前请求的语言翻译好。
- 字段：`ID`、`Title`、`Text`、`Label`（按钮文字）、`URL`（本站路径，以 `/` 开头）、`Badge`（简短状态，可空）、`Tone`（`""`、`info`、`success` 或 `warning`）、`Order`（小的在前）。

```go
e.Hooks.AddFilter(hook.UserAccountActions, func(value interface{}, args ...interface{}) interface{} {
    list, _ := value.([]user.AccountAction)
    c, _ := args[0].(*gin.Context)
    // 根据 user.CurrentUser(c) 决定提供什么入口。
    return append(list, user.AccountAction{
        ID: "orders", Title: "我的订单", Text: "查看和下载已购买的内容。",
        Label: "查看订单", URL: "/account/orders", Order: 20,
    })
}, 10)
```

主题在账户页用 `accountActions` 渲染这份列表。未登录时它返回空；没有标题或按钮文字、地址不是本站路径的条目会被去掉；按 `Order` 排序，最多 6 个：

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

## 公开徽章

`user.public_badges`（`hook.UserPublicBadges`）让插件给会员加一个显示在名字旁边的公开标识，例如「GoPress 开发者」「认证卖家」。和账户操作一样，插件只提供数据，由主题负责画。

- filter value：`[]user.PublicBadge`；`args[0]` 是这位会员的用户 ID（`uint`），`args[1]` 是当前请求的 `*gin.Context`，用来翻译文字。
- 只为这位会员添加徽章，并且只添加可以公开的内容。
- 字段：`Source`（你的插件 slug）、`Key`（插件内的徽章标识，例如 `developer`；`Source` 和 `Key` 只能用小写字母、数字和连字符）、`Label`（纯文本，已翻译）、`URL`（可空，本站路径，以 `/` 开头）、`Level`（`official`、`verified` 或 `info`）。

```go
e.Hooks.AddFilter(hook.UserPublicBadges, func(value interface{}, args ...interface{}) interface{} {
    list, _ := value.([]user.PublicBadge)
    userID, _ := args[0].(uint)
    if !isSeller(userID) {
        return list
    }
    return append(list, user.PublicBadge{
        Source: "my-shop", Key: "seller", Label: "认证卖家",
        URL: "/sellers/" + strconv.FormatUint(uint64(userID), 10), Level: user.BadgeLevelVerified,
    })
}, 10)
```

主题用 `userBadges .Ctx <用户 ID>` 在名字旁边显示徽章。没有文字、`Source` 或 `Key` 格式不对的徽章会被去掉；地址不是本站路径的会被清空；同一个 `Source` 和 `Key` 只留一个；按等级（`official`、`verified`、`info`）排序，最多 3 个。同一个请求里每位会员只查询一次，页面上同一个名字出现多次也只查一次：

```gotemplate
<a href="/members/{{.Author.ID}}">{{.Author.DisplayName}}</a>
{{range userBadges $.Ctx .Author.ID}}
    {{if .URL}}<a class="badge badge-{{.Level}}" href="{{.URL}}">{{.Label}}</a>
    {{else}}<span class="badge badge-{{.Level}}">{{.Label}}</span>{{end}}
{{end}}
```

## 菜单 Hook

| Hook 名称 | Go 常量 | 用途 |
|---|---|---|
| `menu.location.resolve` | `hook.MenuLocationResolve` | filter，菜单位置解析后、返回主题前。filter value: `*menu.Menu`；args: `location string` |
| `menu.deleted` | `hook.MenuDeleted` | action，菜单删除后。args: `menuID uint` |

多语言插件用这两个 hook 实现透明的语言菜单切换，core/menu 不知道多语言存在。

## Admin 扩展 Hook

集中暴露在 `core/admin/content_tabs.go` 和 `core/hook/constants.go`：

| Hook 名称 | Go 常量 | 用途 |
|---|---|---|
| `admin.content_list.tabs` | `admin.HookContentListTabs` | filter，向内容列表上方注入过滤 Tab。filter value: `[]admin.ContentListTab`；args: `*gin.Context, typeName string` |
| `admin.content.permalink_prefix` | `admin.HookContentPermalinkPrefix` | filter，内容编辑页永久链接前缀注入。filter value: `string`；args: `*gin.Context, *content.Content` |
| `admin.content_form.fields` | `hook.AdminContentFormFields` | filter，内容编辑/创建页的 meta box 插槽。filter value: `template.HTML`；args: `*content.Content, *content.ContentTypeDef`。模板中由 `{{renderHook "admin.content_form.fields" .Item .TypeDef}}` 渲染 |
| `admin.content.saved` | `hook.AdminContentSaved` | action，内容行保存后。args: `*gin.Context, *content.Content`。插件按自己的 form key 持久化到 `gp_content_meta` |
| `admin.notices` | `hook.AdminNotices` | filter，后台每个页面顶部的通知。filter value: `[]notice.Notice`；args: `*gin.Context, lang string` |

详见 [后台扩展点](../admin/extension-points.md)。

## 更新检查 Hook

| Hook 名称 | Go 常量 | 用途 |
|---|---|---|
| `updatecheck.response` | `hook.UpdateCheckResponse` | filter，提供更新检查服务的插件在返回结果前调用。filter value: `updatecheck.Response`；args: `updatecheck.Request, *gin.Context`。另一个插件可以借此加入签名公告包（`Notices`）或调低 `TTLSeconds`，两个插件互不依赖 |

## SEO Hook

| Hook 名称 | Go 常量 | 用途 |
|---|---|---|
| `seo.content.meta` | `hook.SEOContentMeta` | filter，单页内容 SEOMeta 渲染前。filter value: `rewrite.SEOMeta`；args: `*content.Content, map[string]string contentMeta`。插件按 meta 值覆盖 SEO 字段 |
| `seo.page.meta` | `hook.SEOPageMeta` | filter，首页和内容类型归档页的 SEOMeta 渲染前。filter value: `rewrite.SEOMeta`；args: `*gin.Context, string contentType`。首页的 contentType 为空；不在请求中时 Context 为 nil |

参考实现见 [seo-extras 插件](../plugins/seo-extras.md)。

## Sitemap Hook

```go
type TransformerHandle  // 由 SitemapGenerator.AddTransformer 返回
e.Sitemap.AddTransformer(fn) TransformerHandle
e.Sitemap.RemoveTransformer(handle)
```

插件可通过 `engine.Sitemap.AddTransformer()` 拦截每条 URL 条目，追加 hreflang 备选链接或衍生多语言副本（多语言插件据此实现 sitemap 翻译组）。

## 通用 Pattern

**Core 只定义**：数据结构 + hook 名 + 触发点  
**插件按需注入实现**：在 Activate 时 AddAction / AddFilter，记录 handle  
**单语言/无插件场景**：filter pass-through，行为零差异  
**Deactivate 干净下线**：RemoveAction / RemoveFilter 按 handle 摘除

这套 pattern 让 GoPress 的"核心 + 插件生态"可持续扩展，新功能不一定要进 core——通常一个插件 + 几个 hook 就能完成。
