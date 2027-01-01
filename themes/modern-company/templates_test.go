package moderncompany

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/gin-gonic/gin"

	"github.com/0xmattg/go-press/core"
	"github.com/0xmattg/go-press/core/content"
	coreI18n "github.com/0xmattg/go-press/core/i18n"
	"github.com/0xmattg/go-press/core/rewrite"
	coreTheme "github.com/0xmattg/go-press/core/theme"
)

func TestTemplatesCompile(t *testing.T) {
	theme := NewWithDB(nil, ".")
	if err := theme.handler.LoadPageTemplates(theme); err != nil {
		t.Fatal(err)
	}
}

func TestDemoSeedDoesNotDefineAdmin(t *testing.T) {
	var data core.SeedData
	if _, err := toml.DecodeFile("demo/data/seed.toml", &data); err != nil {
		t.Fatal(err)
	}
	if data.Admin.Username != "" || data.Admin.Password != "" {
		t.Fatal("theme demo seed must not define admin credentials")
	}
}

func TestBaseTemplateUsesSEOTitleWhenAvailable(t *testing.T) {
	tmpl := newBaseTemplateTest(t)
	data := PageData{
		Title:    "Visible Title",
		Settings: map[string]string{"site_name": "Hurricane Techs"},
		SEO:      rewrite.SEOMeta{Title: "Custom SEO Title"},
	}

	var out bytes.Buffer
	if err := tmpl.ExecuteTemplate(&out, "base", data); err != nil {
		t.Fatalf("execute base template: %v", err)
	}
	if !strings.Contains(out.String(), "<title>Custom SEO Title</title>") {
		t.Fatalf("expected SEO title, got: %s", out.String())
	}
}

func TestBaseTemplateFallsBackWhenSEOTitleEmpty(t *testing.T) {
	tmpl := newBaseTemplateTest(t)
	data := PageData{Title: "Visible Title", Settings: map[string]string{"site_name": "Hurricane Techs"}}

	var out bytes.Buffer
	if err := tmpl.ExecuteTemplate(&out, "base", data); err != nil {
		t.Fatalf("execute base template: %v", err)
	}
	if !strings.Contains(out.String(), "<title>Visible Title - Hurricane Techs</title>") {
		t.Fatalf("expected fallback title, got: %s", out.String())
	}
}

func TestBaseTemplateEmitsXCardForArticleSEO(t *testing.T) {
	tmpl := newBaseTemplateTest(t)
	article := PageData{
		Title: "Cleanroom Testing",
		// Core's generic single-content renderer identifies blog posts by their
		// registered content type ("post"), not the archive presentation name
		// ("blog"). X Card output therefore follows the generic SEO contract.
		ActivePage: "post",
		Settings:   map[string]string{"site_name": "Hurricane Techs"},
		SEO: rewrite.SEOMeta{
			OGType:        "article",
			OGTitle:       "Cleanroom Testing",
			OGDescription: "A practical guide.",
			OGImage:       "https://example.test/uploads/cleanroom.jpg",
		},
	}

	var out bytes.Buffer
	if err := tmpl.ExecuteTemplate(&out, "base", article); err != nil {
		t.Fatalf("execute article template: %v", err)
	}
	for _, want := range []string{
		`<meta name="twitter:card" content="summary_large_image">`,
		`<meta name="twitter:title" content="Cleanroom Testing">`,
		`<meta name="twitter:description" content="A practical guide.">`,
		`<meta name="twitter:image" content="https://example.test/uploads/cleanroom.jpg">`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("article head is missing %q: %s", want, out.String())
		}
	}

	article.SEO.OGType = "website"
	out.Reset()
	if err := tmpl.ExecuteTemplate(&out, "base", article); err != nil {
		t.Fatalf("execute non-article template: %v", err)
	}
	if strings.Contains(out.String(), `name="twitter:`) {
		t.Fatalf("non-article page should not emit theme-specific X Card tags: %s", out.String())
	}
}

func TestContentMegaMenuForURLUsesRewriteSlugFromRegistry(t *testing.T) {
	engine := newArchiveURLTestEngine()
	svc := &PageService{
		SEOPageService: coreTheme.SEOPageService{Registry: engine.Registry},
		rewriteEngine:  engine.Rewrite,
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "https://example.test/", nil)

	tests := []struct {
		name        string
		rawURL      string
		contentType string
	}{
		{name: "theme rewrite slug", rawURL: "/projects", contentType: "showcase"},
		{name: "localized theme rewrite slug", rawURL: "/es/projects", contentType: "showcase"},
		{name: "core rewrite slug", rawURL: "/blog", contentType: "post"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			menu := svc.ContentMegaMenuForURL(c, tt.rawURL)
			if menu.ContentType != tt.contentType {
				t.Fatalf("ContentMegaMenuForURL(%q).ContentType = %q, want %q", tt.rawURL, menu.ContentType, tt.contentType)
			}
		})
	}

	if menu := svc.ContentMegaMenuForURL(c, "/showcase"); menu.ContentType != "" {
		t.Fatalf("ContentMegaMenuForURL(%q).ContentType = %q, want empty", "/showcase", menu.ContentType)
	}
}

func TestContentTaxonomyURLUsesCanonicalTaxonomyPath(t *testing.T) {
	engine := newArchiveURLTestEngine()
	svc := &PageService{rewriteEngine: engine.Rewrite}
	if got := svc.contentTaxonomyURL("category", "cleanroom-standards"); got != "/category/cleanroom-standards" {
		t.Fatalf("contentTaxonomyURL() = %q", got)
	}
}

func TestRedirectLegacyTaxonomyFilterPreservesLanguage(t *testing.T) {
	engine := newArchiveURLTestEngine()
	engine.I18n = coreI18n.NewManager("en")
	theme := &ModernCompanyTheme{engine: engine}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "https://example.test/blog?category=cleanroom-standards", nil)
	c.Set(coreI18n.CtxKeyLang, "es")

	if !theme.redirectLegacyTaxonomyFilter(c) {
		t.Fatal("expected legacy taxonomy filter to redirect")
	}
	if recorder.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d", recorder.Code)
	}
	if location := recorder.Header().Get("Location"); location != "/es/category/cleanroom-standards" {
		t.Fatalf("Location = %q", location)
	}
}

func TestTemplatesDoNotGenerateLegacyTaxonomyQueryLinks(t *testing.T) {
	paths := []string{
		"templates/pages/blog.tmpl",
		"templates/pages/post-detail.tmpl",
		"templates/pages/services.tmpl",
	}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "?category=") || strings.Contains(string(body), "?tag=") {
			t.Fatalf("%s still contains a legacy taxonomy query link", path)
		}
	}
}

func TestBlogArchiveUsesEighteenItemsPerPage(t *testing.T) {
	theme := NewWithDB(nil, ".")
	if got := theme.ArchivePageSize("post"); got != 18 {
		t.Fatalf("post archive page size = %d, want 18", got)
	}
}

func TestBlogTemplateRendersCorePagination(t *testing.T) {
	body, err := os.ReadFile("templates/pages/blog.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	templateBody := string(body)
	for _, want := range []string{"{{with .Pagination}}", ".TotalPages", "archivePageWindow", "archivePageURL", `aria-current="page"`} {
		if !strings.Contains(templateBody, want) {
			t.Fatalf("blog template is missing pagination marker %q", want)
		}
	}
}

func TestBlogTemplateLinksCardImagesToPost(t *testing.T) {
	body, err := os.ReadFile("templates/pages/blog.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	templateBody := string(body)
	link := `<a href="{{langPrefixURL $.Ctx (contentURL . "post")}}" class="blog-card-image-link" aria-label="{{.Title}}">`
	if !strings.Contains(templateBody, link) {
		t.Fatalf("blog card image link is missing: %s", link)
	}
}

func TestTaxonomyArchiveLinksPreserveRequestLanguage(t *testing.T) {
	body, err := os.ReadFile("templates/pages/taxonomy-archive.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(body), `href="{{langPrefixURL $.Ctx .DetailURL}}"`); got != 4 {
		t.Fatalf("language-aware detail link expressions = %d, want 4", got)
	}

	mgr := coreI18n.NewManager("en")
	tmpl, err := template.New("taxonomy-archive").Funcs(template.FuncMap{
		"T": func(_ *gin.Context, key string) string { return key },
		"langPrefixURL": func(c *gin.Context, path string) string {
			return coreTheme.LanguagePrefixURL(c, mgr, path)
		},
		"responsiveImage": func(string, string, string, string, string) template.HTML {
			return ""
		},
	}).Parse(string(body))
	if err != nil {
		t.Fatalf("parse taxonomy archive template: %v", err)
	}

	for _, taxonomyType := range []string{"tag", "category"} {
		t.Run(taxonomyType, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "https://example.test/es/"+taxonomyType+"/cleanroom", nil)
			c.Set(coreI18n.CtxKeyLang, "es")

			data := gin.H{
				"Ctx":      c,
				"TaxSlug":  taxonomyType,
				"TermName": "Cleanroom",
				"Items": []map[string]interface{}{
					{
						"DetailURL":   "/blog/cleanroom-design",
						"ContentType": "post",
						"TypeLabel":   "Article",
						"Title":       "Cleanroom design",
						"Excerpt":     "Example",
					},
					{
						"DetailURL":   "/services/cleanroom-testing",
						"ContentType": "service",
						"TypeLabel":   "Service",
						"Title":       "Cleanroom testing",
						"ImageURL":    "/static/uploads/cleanroom.jpg",
					},
				},
			}

			var out bytes.Buffer
			if err := tmpl.ExecuteTemplate(&out, "content", data); err != nil {
				t.Fatalf("render taxonomy archive template: %v", err)
			}
			rendered := out.String()
			for _, path := range []string{"/es/blog/cleanroom-design", "/es/services/cleanroom-testing"} {
				if got := strings.Count(rendered, `href="`+path+`"`); got != 3 {
					t.Fatalf("localized detail link count for %q = %d, want 3: %s", path, got, rendered)
				}
			}
			if strings.Contains(rendered, `href="/blog/cleanroom-design"`) || strings.Contains(rendered, `href="/services/cleanroom-testing"`) {
				t.Fatalf("taxonomy archive rendered an unprefixed detail link: %s", rendered)
			}
		})
	}
}

func TestPostDetailTemplateProvidesSocialShareActions(t *testing.T) {
	body, err := os.ReadFile("templates/pages/post-detail.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	templateBody := string(body)
	for _, want := range []string{
		`https://x.com/intent/tweet?url=`,
		`https://www.facebook.com/sharer/sharer.php?u=`,
		`https://www.linkedin.com/sharing/share-offsite/?url=`,
		`https://www.pinterest.com/pin/create/button/?url=`,
		`{{urlquery .SEO.CanonicalURL}}`,
		`class="post-share-button post-share-copy"`,
		`aria-live="polite"`,
	} {
		if !strings.Contains(templateBody, want) {
			t.Fatalf("post detail template is missing social share marker %q", want)
		}
	}
}

func TestPostShareRailDoesNotConsumeArticleGridWidth(t *testing.T) {
	body, err := os.ReadFile("static/css/style.css")
	if err != nil {
		t.Fatal(err)
	}
	stylesheet := string(body)
	for _, want := range []string{
		`grid-template-columns: minmax(0, 1fr) 320px;`,
		`transform: translateX(-68px);`,
		`@media (max-width: 1380px)`,
	} {
		if !strings.Contains(stylesheet, want) {
			t.Fatalf("post share layout is missing %q", want)
		}
	}
	if strings.Contains(stylesheet, `grid-template-columns: 44px minmax(0, 1fr) 320px;`) {
		t.Fatal("post share rail must not consume a dedicated desktop grid column")
	}
}

// TestHeroSlidesStackPictureAboveCopyOnPhones guards the home banner: hidden
// slides must not take clicks meant for the visible one, and phones show the
// picture above the copy, with the shading on the picture alone.
func TestHeroSlidesStackPictureAboveCopyOnPhones(t *testing.T) {
	body, err := os.ReadFile("static/css/style.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(body)
	for _, marker := range []string{
		"opacity:0; visibility:hidden; transition: opacity 1s ease, visibility 0s linear 1s;",
		".hero-slide.active { opacity:1; visibility:visible; transition-delay: 0s; }",
	} {
		if !strings.Contains(css, marker) {
			t.Errorf("stylesheet is missing %q", marker)
		}
	}
	at := strings.Index(css, ".hero-slider { display: grid; height: auto; }")
	if at < 0 {
		t.Fatal("phones do not size the banner by its slides")
	}
	if media := strings.LastIndex(css[:at], "@media"); !strings.HasPrefix(css[media:], "@media (max-width: 768px)") {
		t.Error("the stacked banner must only apply to phones")
	}
	for _, marker := range []string{
		"flex-direction: column; align-items: stretch; }",
		"aspect-ratio: 3 / 2; max-height: 420px; }",
		"inset: 0 0 auto; width: 100%; aspect-ratio: 3 / 2; max-height: 420px;", // the shading covers the picture only
		".hero-overlay:first-child, .hero-slide::after { display: none; }",
	} {
		if !strings.Contains(css[at:], marker) {
			t.Errorf("phone banner is missing %q", marker)
		}
	}
}

func TestRichTextListsRestoreSemanticMarkers(t *testing.T) {
	body, err := os.ReadFile("static/css/style.css")
	if err != nil {
		t.Fatal(err)
	}
	stylesheet := string(body)
	for _, want := range []string{
		`ul { list-style:none; }`,
		`.detail-body ul { list-style: disc outside; }`,
		`.detail-body ol { list-style: decimal outside; }`,
		`.post-body ul { list-style: disc outside; }`,
		`.post-body ol { list-style: decimal outside; }`,
	} {
		if !strings.Contains(stylesheet, want) {
			t.Fatalf("rich-text list styles are missing %q", want)
		}
	}

	base, err := os.ReadFile("templates/layouts/base.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), `/static/css/style.css?v=91`) {
		t.Fatal("base template must invalidate the cached stylesheet after a style change")
	}
}

func TestRichTextTablesKeepWordsWhole(t *testing.T) {
	body, err := os.ReadFile("static/css/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"max-width: 20em;\n    word-break: normal;\n    overflow-wrap: break-word;",                           // cells undo the article's break-word
		":where(.post-body, .detail-body) table:has(tr > :nth-child(6)) {\n    display: block;",               // wide tables scroll at any width
		"@media (max-width: 1024px) {\n    :where(.post-body, .detail-body) table {\n        display: block;", // tablets and phones
		".detail-content { min-width: 0; }",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("rich-text table styles are missing %q", want)
		}
	}
}

// TestNavigationFoldsBeforeLinksOverflow guards the header: Spanish links need
// about 1230px, and body hides what runs past the edge, so links that do not
// fit would be unreachable. Submenus must open by tap and by keyboard too.
func TestNavigationFoldsBeforeLinksOverflow(t *testing.T) {
	read := func(name string) string {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	css := read("static/css/style.css")
	at := strings.Index(css, ".nav-toggle { display: flex; }")
	if at < 0 {
		t.Fatal("the menu never folds behind its toggle")
	}
	if media := strings.LastIndex(css[:at], "@media"); !strings.HasPrefix(css[media:], "@media (max-width: 1240px)") {
		t.Error("the menu must fold below the container's full width")
	}
	for file, want := range map[string][]string{
		"static/css/style.css": {
			".nav-menu > li:focus-within > ul { display: block; }",
			".nav-menu > li.submenu-open > ul { display: block; }",
			"max-height: calc(100dvh - var(--header-height));\n        overflow-y: auto;", // landscape phones
		},
		"static/js/main.js": {
			"link.parentElement.classList.toggle('submenu-open');",
			"toggle.setAttribute('aria-expanded', String(open));",
		},
		"templates/partials/header.tmpl": {`aria-expanded="false" aria-controls="primary-nav"`},
		"templates/layouts/base.tmpl":    {"/static/js/main.js?v=8"},
	} {
		body := read(file)
		for _, marker := range want {
			if !strings.Contains(body, marker) {
				t.Errorf("%s is missing %q", file, marker)
			}
		}
	}
}

func newArchiveURLTestEngine() *core.Engine {
	registry := content.NewRegistry()
	registry.RegisterType(content.ContentTypeDef{
		Name:       "product",
		HasArchive: true,
		Rewrite:    content.RewriteRule{Slug: "products"},
	})
	registry.RegisterType(content.ContentTypeDef{
		Name:       "service",
		HasArchive: true,
		Rewrite:    content.RewriteRule{Slug: "services"},
	})
	registry.RegisterType(content.ContentTypeDef{
		Name:       "showcase",
		HasArchive: true,
		Rewrite:    content.RewriteRule{Slug: "projects"},
	})
	registry.RegisterType(content.ContentTypeDef{
		Name:       "post",
		HasArchive: true,
		Taxonomies: []string{"category", "tag"},
		Rewrite:    content.RewriteRule{Slug: "blog"},
	})
	registry.RegisterTaxonomy(content.TaxonomyDef{Name: "category", Hierarchical: true})
	registry.RegisterTaxonomy(content.TaxonomyDef{Name: "tag"})
	return &core.Engine{
		Registry: registry,
		Rewrite:  rewrite.NewEngine(registry),
	}
}

func newBaseTemplateTest(t *testing.T) *template.Template {
	t.Helper()
	tmpl := template.New("base_test").Funcs(template.FuncMap{
		"currentLang": func(*gin.Context) string { return "en" },
		"settingOr": func(m map[string]string, key, fallback string) string {
			if v := m[key]; v != "" {
				return v
			}
			return fallback
		},
		"seoHeadFor": func(interface{}) template.HTML { return "" },
		"faviconLinks": func(string) template.HTML {
			return ""
		},
		"pageTitleFor": func(data interface{}, fallback string) string {
			return coreTheme.CommonFuncMap()["pageTitleFor"].(func(interface{}, string) string)(data, fallback)
		},
		"responsiveImagePreload": func(string, string) template.HTML { return "" },
		"renderHook":             func(string, interface{}) template.HTML { return "" },
	})
	if _, err := tmpl.Parse(`{{define "header"}}{{end}}{{define "content"}}{{end}}{{define "footer"}}{{end}}`); err != nil {
		t.Fatalf("parse template stubs: %v", err)
	}
	if _, err := tmpl.ParseFiles("templates/layouts/base.tmpl"); err != nil {
		t.Fatalf("parse base template: %v", err)
	}
	return tmpl
}

func TestFooterFallsBackToSiteIdentity(t *testing.T) {
	theme := NewWithDB(nil, ".")
	tmpl, err := template.New("footer_test").Funcs(theme.TemplateFuncs()).ParseFiles("templates/partials/footer.tmpl")
	if err != nil {
		t.Fatalf("parse footer: %v", err)
	}
	render := func(settings map[string]string) string {
		t.Helper()
		var out bytes.Buffer
		if err := tmpl.ExecuteTemplate(&out, "footer", PageData{Settings: settings}); err != nil {
			t.Fatalf("execute footer: %v", err)
		}
		return out.String()
	}

	// A fresh install stores only core site options.
	fresh := render(map[string]string{"site_name": "Acme Labs", "site_description": "Precision tools"})
	year := time.Now().Year()
	for _, want := range []string{"Acme Labs", "Precision tools", fmt.Sprintf("&copy; %d Acme Labs", year)} {
		if !strings.Contains(fresh, want) {
			t.Fatalf("fresh-install footer missing %q:\n%s", want, fresh)
		}
	}
	if strings.Contains(fresh, "Hurricane Techs") {
		t.Fatalf("fresh-install footer shows the demo brand:\n%s", fresh)
	}
	if strings.Contains(fresh, "<li><strong>") {
		t.Fatalf("fresh-install footer renders empty contact rows:\n%s", fresh)
	}

	// A custom copyright text may carry its own year; it must not gain a second one.
	custom := render(map[string]string{"site_name": "Acme Labs", "footer_copyright_text": "2020 Acme Labs Ltd."})
	if !strings.Contains(custom, "&copy; 2020 Acme Labs Ltd.") || strings.Contains(custom, fmt.Sprintf("%d 2020", year)) {
		t.Fatalf("custom copyright text was changed:\n%s", custom)
	}
}
