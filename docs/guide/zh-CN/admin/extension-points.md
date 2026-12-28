# 后台扩展点

GoPress 在 core 侧暴露了一组通用扩展点，允许任何插件向 admin 后台注入功能（不限于多语言或 SEO）。所有扩展点都遵循相同 pattern：

1. **Core 只定义**：数据结构 + hook 名 + 触发点
2. **插件按需注入实现**：在 `Activate` 时注册 filter / action
3. **单插件 / 无插件场景**：filter pass-through、action 无副作用，行为完全不变

下面按已开放的扩展点逐一介绍。

## 插件设置页

插件可通过 Settings Provider 接口提供独立后台设置页。Admin 负责统一路由、
布局、当前后台语言、认证与 `plugin.read` / `plugin.update` 权限；插件负责
设置模板、当前数据和保存逻辑。插件卡片只有在实现对应 Provider 时才显示
「插件设置」入口。

设置模板不得硬编码中文或英文，应使用后台翻译 helper 或组件自己的 locale
文件。如果组件只提供一种语言，后台应回退到可用语言，而不是隐藏设置 UI。

## Dashboard Widget 插槽

插件可通过 `admin.dashboard.widgets` 向控制面板追加可信的
`template.HTML` 组件。filter 的第一个参数是 Dashboard 模板根数据，插件
必须根据 `CurrentRole` 判断是否渲染；组件使用的后台 API 仍须复用 core
认证与独立 RBAC capability，不能只依赖前端隐藏。

`gopress-analytics` 使用该插槽展示访问趋势，其 JSON 接口要求
`analytics.read`。

## 后台通知

插件可以通过 `admin.notices` filter 在后台每个页面顶部显示通知，例如提醒
管理员补全插件设置。filter value 为 `[]notice.Notice`（`core/notice` 包），
args 为当前请求的 `*gin.Context` 和后台语言。按该语言填写文案；页面结构由
后台负责，插件不返回 HTML。

```go
handle := e.Hooks.AddFilter(hook.AdminNotices, func(v interface{}, args ...interface{}) interface{} {
    list := v.([]notice.Notice)
    if gatewayKeySet() {
        return list
    }
    lang, _ := args[1].(string)
    return append(list, notice.Notice{
        Source:    "commerce",         // 插件 slug
        ID:        "gateway-key",      // 在本插件内唯一
        Category:  notice.CategoryConfiguration,
        Severity:  notice.SeverityWarning,
        Title:     t(lang, "gateway.key_missing"),
        Link:      &notice.Link{URL: "/admin/plugins/commerce/settings", Label: t(lang, "gateway.open_settings")},
        Snoozable: true,
        Resource:  "commerce_settings", // 能处理问题的人才能看到
        Action:    "update",
    })
}, 10)
```

- **谁能看到**：拥有 `Resource.Action` 权限的角色；不设置时为 `notice.read`，
  默认只有超级管理员拥有。
- **关闭方式**：`Snoozable` 显示「×」，对当前用户隐藏 `RemindAfter`（1 小时
  到 7 天，默认 24 小时），到期后如仍适用会再次显示；`Acknowledgeable` 显示
  「我已知晓」，对当前用户永久隐藏这个 `Revision`。内容有实质变化、需要大家
  重新阅读时提高 `Revision`。两者都不设置时，通知一直显示，直到过期或插件
  不再提供，适合反映当前状态的通知。
- **限制**：只支持纯文本；标题超过 120 字、正文超过 1000 字会被截断。链接
  必须是 https 或 `/admin/` 开头的后台路径，否则丢弃链接。每个插件最多 10
  条；缺少合法来源、ID 或标题的通知会被丢弃并记录日志。需要自动结束的通知请
  设置 `ExpiresAt`。
- **开销**：每个后台页面都会调用这个 filter，请从内存读取状态，不要在其中
  请求远程服务。

插件停用时移除 filter，它的通知随即消失。

## 敏感操作

绝不能在被盗会话上执行的插件路由（例如向所有站点发布消息），在
`admin.RequirePermission` 之后加上 `engine.RequireSecondFactor()`。当前用户必须
已开启两步验证，并且每次请求都带上验证器 App 上的新验证码，放在表单字段
`otp_code` 或请求头 `X-GoPress-OTP` 里：

```go
group.POST("/broadcasts/:id/publish",
    admin.RequirePermission(e.Auth, e.RBAC, "broadcast", "publish"),
    e.RequireSecondFactor(),
    h.publish)
```

拒绝时返回 JSON `{"ok": false, "error": {"code": ...}}`：
`second_factor_not_enrolled`（403，账号未开启两步验证）、`second_factor_invalid`
（403，验证码错误或已用过）、`second_factor_locked`（429，错误次数过多）或
`second_factor_unavailable`（503）。每个验证码只能用一次，这里不接受恢复码。

返回页面而不是 JSON 的处理函数改用 `engine.VerifySecondFactor(c)`：检查方式
相同，返回 `""` 或上面的错误码，处理函数可以据此带着提示跳回原页面。
`engine.HasSecondFactor(userID)` 用来判断页面上是否把操作显示为可用。

页面上给表单加 `data-second-factor` 属性，后台会在提交前弹出对话框询问验证码，
并作为 `otp_code` 一起提交；也可以在表单里自己放一个 `otp_code` 输入框。账号未
开启两步验证时，请把操作显示为不可用，并链接到 `/admin/account/security`。

## 内容列表过滤 Tab

允许任何插件向 admin 列表页注入过滤条：

```go
// core/admin/content_tabs.go
type ContentListTab struct {
    Key    string // "all" / "en" / "zh" ...
    Label  string // 显示文案
    Count  int    // 计数徽章
    Active bool   // 当前 Tab
    URL    string // href
}
const HookContentListTabs = "admin.content_list.tabs"

// 插件侧注册（以 multilang 为例）
e.Hooks.AddFilter(admin.HookContentListTabs,
    func(v interface{}, args ...interface{}) interface{} {
        tabs := v.([]admin.ContentListTab)
        c := args[0].(*gin.Context)
        typeName := args[1].(string)
        // append 语言 tabs...
        return tabs
    }, 10)
```

配合 [Content Scope API](../architecture/content-scope.md) 注入对应 WHERE 条件，Tab 点击 → URL `?lang=zh` → scope 过滤 → 列表只显示该语言内容。

**如果没有插件注册 filter，hook 返回空切片，Tab 条区域不渲染，列表完全恢复旧行为**。

## Taxonomy 列表过滤 Tab

`admin.HookTaxonomyListTabs` 把同一套请求感知 Tab 契约开放给 Category、Tag
以及其它已注册 taxonomy 列表。Filter 会收到当前 `*gin.Context` 与 taxonomy
type；插件可以追加 `?lang=zh` 等 URL，并注册对应的
[Taxonomy Scope](../architecture/content-scope.md)。

计数、树、父级候选、内容引用次数、创建/更新/删除命令及内容编辑器选择器都
必须消费同一个 Scope。Tab 只是导航和筛选控件，不是授权边界；每个受保护
操作仍须检查对应的 taxonomy RBAC capability。

## 内容编辑页永久链接前缀

让多语言/多站点等插件按需在 URL 前面插入 `/zh`、`/site-2` 之类的段：

```go
// core/admin/content_tabs.go
const HookContentPermalinkPrefix = "admin.content.permalink_prefix"
// filter value: string  (默认 ""，pass-through 即可)
// args: [*gin.Context, *content.Content]

// multilang 实现示例（节选）
func (p *Plugin) adminContentPermalinkPrefix(value any, args ...any) any {
    prefix, _ := value.(string)
    item := args[1].(*content.Content)
    trans, _ := p.repo.GetTranslation(item.ID)
    if trans != nil && trans.LanguageCode != "" && trans.LanguageCode != p.getDefaultLang() {
        return prefix + "/" + trans.LanguageCode  // e.g. "/zh"
    }
    return prefix
}
```

效果：以主题声明的 `product` 内容类型为例，编辑英文产品时永久链接显示 `/products/foo`，编辑中文产品（同 slug）时显示 `/zh/products/foo` —— 在 WPML 模式（同 slug 跨语言共享）下避免运营误判。**未启用插件时 prefix 默认空字符串，行为与单语言完全一致**。

## 内容编辑页 Meta Box 插槽

插件可向内容编辑/创建表单注入额外字段（"meta box"），不需要修改 core 代码：

```go
const AdminContentFormFields = "admin.content_form.fields"
// filter value: template.HTML (初始为空)
// args: [*content.Content, *content.ContentTypeDef]
// 模板中由 {{renderHook "admin.content_form.fields" .Item .TypeDef}} 渲染
```

参考实现见 [seo-extras 插件](../plugins/seo-extras.md)：激活后内容编辑页底部出现折叠的「SEO 设置（可选）」面板，4 个独立字段（_seo_title / _seo_description / _seo_image / _seo_robots），全部可选，留空走默认。

## 内容保存后 Action Hook

插件用来持久化自己的 meta box 字段：

```go
const AdminContentSaved = "admin.content.saved"
// args: [*gin.Context, *content.Content]

e.Hooks.AddAction(hook.AdminContentSaved, func(_ context.Context, args ...interface{}) {
    c := args[0].(*gin.Context)
    item := args[1].(*content.Content)
    // 用 c.PostForm("my_key") 读自己的字段，存到 gp_content_meta
    if err := engine.Content.SaveMeta(item.ID, "my_key", c.PostForm("my_key")); err != nil {
        _ = c.Error(err) // 让后台显示保存失败，而不是提示成功
    }
}, 50)
```

`ContentCreate` 和 `ContentUpdate` 都会触发此 action，所以创建和编辑场景一致。

`SaveMeta` 在独立事务中执行，并按「内容 + key」加锁：同一个 key 并发首次保存只会
留下一行；已有的多行重复数据会被统一更新为新值；数据库错误会原样返回，不会被
当作「记录不存在」再插入一行。请检查返回的错误并通过 `c.Error(err)` 上报。

保存顺序与事务边界：

1. 内容行、内容类型声明的 meta 字段、分类/标签关系在**同一个事务**内提交；任一步
   失败都会整体回滚，后台重新显示表单和错误，不会留下半成品。
2. 事务提交后才触发 `admin.content.saved`。插件字段在这里保存，失败时内容本身已经
   保存，所以必须用 `c.Error(err)` 报告，后台才会提示失败而不是成功。
3. 插件一次写多个字段时，应放在一个事务里（例如 `engine.DB.Transaction` 中用
   `content.NewRepository(tx)` 写入），避免只保存了一部分字段。

直接调用 `CommandService.Create` / `Update` 的扩展，可以用
`content.WithTxParticipant(func(tx *gorm.DB, item *content.Content) error)` 把自己的写入
加入同一个事务：参与者在内容行和 meta 写入之后执行，返回错误会回滚整次保存，且不会
触发内容事件。

## 邮件与通知 Hook

GoPress 的邮件能力拆成两层：`core/mail` 只负责邮件对象和 SMTP 投递；通知规则监听 core 事件并调用邮件服务。插件可以过滤邮件对象、监听发送结果，或改写默认联系留言通知的收件人/主题/正文。

| Hook | 类型 | 用途 |
|---|---|---|
| `content.created` | action | 内容创建并保存 meta 后触发。args: `*content.Content, map[string]string` |
| `mail.message` | filter | 发送前修改 `mail.Message` |
| `mail.before_send` | action | SMTP 投递前观察邮件对象 |
| `mail.sent` | action | 投递成功后触发 |
| `mail.failed` | action | 投递失败后触发。args: `mail.Message, error` |
| `notification.contact_message.recipients` | filter | 修改新联系留言通知收件人，value: `[]string` |
| `notification.contact_message.subject` | filter | 修改新联系留言通知主题，value: `string` |
| `notification.contact_message.body` | filter | 修改新联系留言通知正文，value: `string` |

联系留言是纯文本，但和其他内容一样以 HTML 形式存储：`item.Content` 里的 `'`、`<` 等字符是转义过的。要取留言原文，用 `content.ContactMessageText(item)`。自己创建 `contact_message` 时，先用 `html.EscapeString` 转义正文；用 `CreateContactMessage` 则不需要。

示例：把联系留言通知同时发给销售邮箱：

```go
e.Hooks.AddFilter(hook.NotificationContactMessageRecipients,
    func(value interface{}, args ...interface{}) interface{} {
        recipients, _ := value.([]string)
        return append(recipients, "sales@example.com")
    }, 20)
```

插件如果需要主动发送自己的通知邮件，不要直接访问 SMTP 配置或具体 driver，而是通过 core 暴露的 `mail.Sender` 能力：

```go
sender := plugin.MailSender(app)
if sender == nil {
    return
}

err := sender.Send(ctx, mail.Message{
    To:      []string{"admin@example.com"},
    Subject: "Plugin notification",
    Text:    "Something happened.",
})
```

主题侧也可以通过 `theme.App.MailSender()` 或嵌入 `BaseTheme` 后的 `t.MailSender()` 获取同一个能力，用于主题自有表单或前台 workflow 的通知。主题仍然不应该关心 SMTP 主机、Gmail app key、`go-mail` / `stdlib` 等传输细节；更推荐的默认模式仍是：主题保存内容或触发 core hook，通知规则/插件监听后发邮件。

SMTP 配置、通知开关和投递逻辑都留在 core 或插件扩展点里。

## 前台模板插槽

虽然不属于"后台"，但同样是 core 暴露的扩展点：

| Hook | 用途 |
|---|---|
| `theme.head.end` | `</head>` 前注入站点级 `<meta>` / `<script>` / `<link>` |
| `theme.body.open` | `<body>` 后立即注入 GTM noscript、公告条等 |
| `theme.footer.end` | `</body>` 前注入延迟脚本、客服 widget、热力图等 |
| `header.nav.after` | 导航列表尾部注入多语言切换器、用户菜单等 |

主题在导航尾部声明：

```gotemplate
{{renderHook "header.nav.after" .}}
```

主题在基础布局中声明全局页面插槽：

```gotemplate
{{renderHook "theme.head.end" .}}
{{renderHook "theme.body.open" .}}
{{renderHook "theme.footer.end" .}}
```

插件注册同名 filter 输出 HTML。多语言插件消费 `header.nav.after`，`code-snippets` 插件消费三个 `theme.*` 插槽。详见 [主题前台扩展插槽](../themes/overview.md) 和 [Hook 系统](../architecture/hooks.md)。

## 内容安全策略（CSP）来源

活动主题是主题包时，前台响应带有只执行本站脚本的内容安全策略（见[主题包](../themes/theme-packages.md#内容安全策略csp)）。插件的前台输出需要更多来源时，例如内嵌支付组件要加载服务商的 SDK，用 `frontend.csp` filter 声明：

```go
e.Hooks.AddFilter(hook.FrontendCSP, func(value interface{}, args ...interface{}) interface{} {
    sources, ok := value.(core.CSPSources)
    c, isRequest := args[0].(*gin.Context)
    if !ok || !isRequest || !strings.HasPrefix(c.Request.URL.Path, "/checkout/pay/") {
        return value
    }
    sources.Script = append(sources.Script, "https://js.provider.example")
    sources.Frame = append(sources.Frame, "https://pay.provider.example")
    sources.Connect = append(sources.Connect, "https://api.provider.example")
    return sources
}, 50)
```

- `core.CSPSources` 每个指令一个列表：`Script`、`Style`、`Font`、`Image`、`Media`、`Frame`、`Connect`。可以写域名（`https://cdn.example.com`、`*.example.com`）、`'self'`、内联脚本的哈希（`'sha256-…'`）；`Script` 以外还可以写 `https:`、`data:`、`blob:`。
- 会让任意脚本执行的来源会被丢弃并记日志：`'unsafe-inline'`、`'unsafe-eval'`、`'unsafe-hashes'`、`'strict-dynamic'`、`*`、脚本的 `https:`，以及带分隔符的值。明文 HTTP 只接受 `localhost` 和 `127.0.0.1`。
- 同一路径、同样的设置要返回同样的来源：缓存的页面复用正文，每次响应重新加上策略。
- 活动主题是 GoPress 内置主题时，这个 filter 不会被调用。
- 处理器自己设置了 `Content-Security-Policy` 响应头时，以处理器的为准。

## 设计原则回顾

- 主题/插件之间**不直接交互**，core 是唯一交汇点
- 每个扩展点都有"无插件时的默认行为"——core 自身完整可用，插件只是增强
- Hook 都返回 `Handle`，插件 `Deactivate` 时按 handle 摘除，运行时即可完整下线，无需重启
- 插件启停后 core 会重建 Router 并清理相关缓存，使中间件、路由、后台 UI
  和前台输出同步反映当前状态
