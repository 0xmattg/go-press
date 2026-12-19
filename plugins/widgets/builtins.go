package widgets

import (
	"fmt"
	"html/template"
	"strconv"

	"github.com/0xmattg/go-press/core/content"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/menu"
	"github.com/0xmattg/go-press/core/rewrite"
	"github.com/0xmattg/go-press/core/taxonomy"
	coreTheme "github.com/0xmattg/go-press/core/theme"
	"github.com/0xmattg/go-press/core/widget"
)

const (
	defaultListLimit = 5
	maxListLimit     = 50
)

// builtinTypes returns the widget types this plugin ships with.
func (p *Plugin) builtinTypes() []widget.Type {
	return []widget.Type{
		{
			Name: "text", Label: "Text", Description: "Rich text with shortcodes.",
			Fields: []widget.Field{{Name: "content", Label: "Content", Kind: widget.FieldTextarea, Help: "HTML is sanitized; shortcodes are expanded."}},
			Render: p.renderText,
		},
		{
			Name: "custom_html", Label: "Custom HTML", Description: "Sanitized HTML block.",
			Fields: []widget.Field{{Name: "html", Label: "HTML", Kind: widget.FieldTextarea}},
			Render: p.renderCustomHTML,
		},
		{
			Name: "recent_posts", Label: "Recent posts", Description: "Latest published posts.",
			Fields: []widget.Field{
				{Name: "limit", Label: "Number of posts", Kind: widget.FieldNumber, Default: "5"},
				{Name: "show_date", Label: "Show date", Kind: widget.FieldCheckbox, Default: "1"},
			},
			Render: p.renderRecentPosts,
		},
		{
			Name: "categories", Label: "Categories", Description: "Post categories with counts.",
			Fields: termFields("10"),
			Render: p.termRenderer("category"),
		},
		{
			Name: "tags", Label: "Tags", Description: "Most used tags.",
			Fields: termFields("20"),
			Render: p.termRenderer("post_tag"),
		},
		{
			Name: "menu", Label: "Navigation menu", Description: "Show one of the site menus.",
			Fields: []widget.Field{{Name: "menu_id", Label: "Menu", Kind: widget.FieldSelect}},
			Render: p.renderMenu,
		},
		{
			Name: "search", Label: "Search", Description: "Site search form.",
			Fields: []widget.Field{
				{Name: "placeholder", Label: "Placeholder", Kind: widget.FieldText, Default: "Search…"},
				{Name: "button", Label: "Button text", Kind: widget.FieldText, Default: "Search"},
			},
			Render: p.renderSearch,
		},
	}
}

func termFields(limit string) []widget.Field {
	return []widget.Field{
		{Name: "limit", Label: "Maximum terms", Kind: widget.FieldNumber, Default: limit},
		{Name: "show_count", Label: "Show post count", Kind: widget.FieldCheckbox, Default: "1"},
		{Name: "order", Label: "Order", Kind: widget.FieldSelect, Default: taxonomy.PublicOrderCount, Options: []widget.Option{
			{Value: taxonomy.PublicOrderCount, Label: "Most used"},
			{Value: taxonomy.PublicOrderName, Label: "Name"},
		}},
	}
}

func clampLimit(n int) int {
	if n < 1 {
		return defaultListLimit
	}
	if n > maxListLimit {
		return maxListLimit
	}
	return n
}

func (p *Plugin) renderText(rc *widget.RenderContext, in widget.Instance) (template.HTML, error) {
	clean := content.SanitizeHTML(in.Settings.Get("content", ""))
	if clean == "" {
		return "", nil
	}
	if p.engine == nil {
		return template.HTML(clean), nil
	}
	return p.engine.RenderShortcodes(rc.Context(), clean, rc.Data), nil
}

func (p *Plugin) renderCustomHTML(_ *widget.RenderContext, in widget.Instance) (template.HTML, error) {
	return template.HTML(content.SanitizeHTML(in.Settings.Get("html", ""))), nil
}

func (p *Plugin) renderSearch(rc *widget.RenderContext, in widget.Instance) (template.HTML, error) {
	return execTemplate("search", struct{ Action, Placeholder, Button string }{
		Action:      p.localURL(rc, "/search"),
		Placeholder: in.Settings.Get("placeholder", "Search…"),
		Button:      in.Settings.Get("button", "Search"),
	})
}

func (p *Plugin) renderRecentPosts(rc *widget.RenderContext, in widget.Instance) (template.HTML, error) {
	if p.engine == nil || p.engine.DB == nil {
		return "", nil
	}
	db := content.ScopedDB(rc.Request, p.engine.DB.WithContext(rc.Context()))
	posts, err := content.NewQuery(db).Type("post").Published().
		OrderBy("published_at", "DESC").Limit(clampLimit(in.Settings.Int("limit", defaultListLimit))).Get()
	if err != nil {
		return "", fmt.Errorf("widgets: recent posts: %w", err)
	}
	showDate := in.Settings.Bool("show_date", true)
	items := make([]link, 0, len(posts))
	for _, post := range posts {
		item := link{URL: p.localURL(rc, p.engine.Rewrite.BuildURL(post.Type, post.Slug)), Label: post.Title}
		if showDate && post.PublishedAt != nil {
			item.Meta = post.PublishedAt.Format("2006-01-02")
		}
		items = append(items, item)
	}
	return renderLinks(items)
}

func (p *Plugin) termRenderer(tax string) widget.Renderer {
	return func(rc *widget.RenderContext, in widget.Instance) (template.HTML, error) {
		if p.engine == nil || p.engine.Taxonomy == nil {
			return "", nil
		}
		order := in.Settings.Get("order", taxonomy.PublicOrderCount)
		if order != taxonomy.PublicOrderName {
			order = taxonomy.PublicOrderCount
		}
		limit := clampLimit(in.Settings.Int("limit", defaultListLimit))
		terms, err := p.engine.Taxonomy.ListPublicContext(taxonomy.RequestContext(rc.Request), tax, order, limit, true)
		if err != nil {
			return "", fmt.Errorf("widgets: %s terms: %w", tax, err)
		}
		showCount := in.Settings.Bool("show_count", true)
		items := make([]link, 0, len(terms))
		for _, t := range terms {
			item := link{URL: p.localURL(rc, rewrite.BuildTaxonomyURL(tax, t.Term.Slug)), Label: t.Term.Name}
			if showCount {
				item.Meta = "(" + strconv.Itoa(t.Count) + ")"
			}
			items = append(items, item)
		}
		return renderLinks(items)
	}
}

func (p *Plugin) renderMenu(rc *widget.RenderContext, in widget.Instance) (template.HTML, error) {
	if p.engine == nil || p.engine.Menus == nil {
		return "", nil
	}
	id, err := strconv.ParseUint(in.Settings.Get("menu_id", ""), 10, 64)
	if err != nil || id == 0 {
		return "", nil
	}
	m := p.engine.Menus.GetByIDCached(uint(id))
	if m == nil {
		return "", nil
	}
	return renderLinks(p.menuLinks(rc, m.Items))
}

func (p *Plugin) menuLinks(rc *widget.RenderContext, items []menu.Item) []link {
	out := make([]link, 0, len(items))
	for _, it := range items {
		out = append(out, link{
			URL:      p.localURL(rc, it.URL),
			Label:    it.Title,
			Blank:    it.Target == "_blank",
			Children: p.menuLinks(rc, it.Children),
		})
	}
	return out
}

// localURL adds the current language prefix to a site-relative path.
func (p *Plugin) localURL(rc *widget.RenderContext, path string) string {
	if p.engine == nil || rc == nil || rc.Request == nil {
		return path
	}
	return coreTheme.LanguagePrefixURL(rc.Request, p.engine.I18n, path)
}

// currentLanguage returns the request language, or the site default.
func (p *Plugin) currentLanguage(rc *widget.RenderContext) string {
	if rc != nil && rc.Request != nil {
		if v, ok := rc.Request.Get(coreI18n.CtxKeyLang); ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	if p.engine != nil && p.engine.I18n != nil {
		return p.engine.I18n.DefaultLang()
	}
	return ""
}
