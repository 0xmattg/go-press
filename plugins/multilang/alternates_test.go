package multilang

import (
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/option"
	"github.com/0xmattg/go-press/core/rewrite"
)

// bilingualArticles has an English article (1) with a Chinese translation (2),
// an English article whose translation is a draft (3, 4), and an older article
// without a language record (5).
func bilingualArticles(t *testing.T) *Plugin {
	t.Helper()
	p, db := multilangTaxonomyTestPlugin(t)
	p.engine.Registry.RegisterType(content.ContentTypeDef{Name: "post", HasArchive: true, Rewrite: content.RewriteRule{Slug: "blog"}, Taxonomies: []string{"category", "item_cat"}})
	p.engine.Registry.RegisterType(content.ContentTypeDef{Name: "note", HasArchive: true, Rewrite: content.RewriteRule{Slug: "notes"}})
	p.engine.Registry.RegisterTaxonomy(content.TaxonomyDef{Name: "item_cat", RewriteSlug: "item-category"})
	for _, stmt := range []string{
		`ALTER TABLE gp_plgn_multilang_translations ADD COLUMN trid INTEGER`,
		`ALTER TABLE gp_plgn_multilang_translations ADD COLUMN source_content_id INTEGER`,
		`ALTER TABLE gp_plgn_multilang_translations ADD COLUMN created_at DATETIME`,
		`CREATE TABLE gp_content_meta (id INTEGER PRIMARY KEY, content_id INTEGER, meta_key TEXT, meta_value TEXT)`,
		`INSERT INTO gp_contents (id, type, status, slug, published_at) VALUES
			(1, 'post', 'published', 'filters', '2026-01-01'), (2, 'post', 'published', 'guolvqi', '2026-01-01'),
			(3, 'post', 'published', 'doors', '2026-01-01'), (4, 'post', 'draft', 'men', NULL),
			(5, 'post', 'published', 'old', '2026-01-01')`,
		`INSERT INTO gp_plgn_multilang_translations (content_id, language_code, trid) VALUES (1, 'en', 1), (2, 'zh', 1), (3, 'en', 2), (4, 'zh', 2)`,
		`INSERT INTO gp_terms (id, name, slug) VALUES (1, 'HEPA', 'hepa'), (2, 'Doors', 'doors')`,
		`INSERT INTO gp_taxonomies (id, term_id, taxonomy) VALUES (1, 1, 'item_cat'), (2, 2, 'item_cat')`,
		`INSERT INTO gp_term_relationships (content_id, taxonomy_id) VALUES (1, 1), (2, 1), (3, 2)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// Every row is its own sitemap entry. Listing its translations as extra
// entries would repeat each of them once per language.
func TestSitemapListsEveryPageOnce(t *testing.T) {
	p := bilingualArticles(t)
	const site = "https://example.test"
	entry := func(e rewrite.SitemapEntry, path string) []string {
		e.URL.Loc = site + path
		p.sitemapTransformer(&e)
		var out []string
		if !e.Skip {
			out = append(out, e.URL.Loc)
		}
		for _, extra := range e.Extra {
			out = append(out, extra.Loc)
		}
		return out
	}
	post := func(id uint) rewrite.SitemapEntry { return rewrite.SitemapEntry{ContentType: "post", ContentID: id} }
	term := func(id uint) rewrite.SitemapEntry {
		return rewrite.SitemapEntry{TaxonomyType: "item_cat", TaxonomyID: id}
	}
	for name, tc := range map[string]struct {
		got, want []string
	}{
		"English article":          {entry(post(1), "/blog/filters"), []string{site + "/blog/filters"}},
		"Chinese article":          {entry(post(2), "/blog/guolvqi"), []string{site + "/zh/blog/guolvqi"}},
		"draft translation":        {entry(post(3), "/blog/doors"), []string{site + "/blog/doors"}},
		"no language record":       {entry(post(5), "/blog/old"), []string{site + "/blog/old"}},
		"home":                     {entry(rewrite.SitemapEntry{}, "/"), []string{site + "/", site + "/zh/"}},
		"archive":                  {entry(rewrite.SitemapEntry{ContentType: "post"}, "/blog"), []string{site + "/blog", site + "/zh/blog"}},
		"archive without articles": {entry(rewrite.SitemapEntry{ContentType: "note"}, "/notes"), []string{site + "/notes"}},
		"shared term":              {entry(term(1), "/item-category/hepa"), []string{site + "/item-category/hepa", site + "/zh/item-category/hepa"}},
		"term with English only":   {entry(term(2), "/item-category/doors"), []string{site + "/item-category/doors"}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: sitemap lists %v, want %v", name, tc.got, tc.want)
		}
	}
}

// The <head> of a page names the same addresses as the sitemap: itself, its
// translations and x-default, or nothing when it has no translation.
func TestPagesLinkTheirTranslations(t *testing.T) {
	p := bilingualArticles(t)
	const site = "https://example.test"
	links := func(value interface{}) map[string]string {
		out := map[string]string{}
		for _, link := range value.(rewrite.SEOMeta).Alternates {
			out[link.HrefLang] = link.Href
		}
		return out
	}
	both := func(path, zh string) map[string]string {
		return map[string]string{"en": site + path, "zh": site + zh, "x-default": site + path}
	}
	c := &gin.Context{}
	hepa, err := p.engine.Taxonomy.GetTaxonomy(1)
	if err != nil {
		t.Fatal(err)
	}
	doors, err := p.engine.Taxonomy.GetTaxonomy(2)
	if err != nil {
		t.Fatal(err)
	}
	meta := rewrite.SEOMeta{Title: "Kept"}
	for name, tc := range map[string]struct{ got, want map[string]string }{
		"English article":    {links(p.contentSEOMeta(meta, &content.Content{ID: 1, Type: "post"})), both("/blog/filters", "/zh/blog/guolvqi")},
		"Chinese article":    {links(p.contentSEOMeta(meta, &content.Content{ID: 2, Type: "post"})), both("/blog/filters", "/zh/blog/guolvqi")},
		"draft translation":  {links(p.contentSEOMeta(meta, &content.Content{ID: 3, Type: "post"})), map[string]string{}},
		"no language record": {links(p.contentSEOMeta(meta, &content.Content{ID: 5, Type: "post"})), map[string]string{}},
		"home":               {links(p.pageSEOMeta(meta, c, "")), both("/", "/zh/")},
		"archive":            {links(p.pageSEOMeta(meta, c, "post")), both("/blog", "/zh/blog")},
		"empty archive":      {links(p.pageSEOMeta(meta, c, "note")), map[string]string{}},
		"shared term":        {links(p.taxonomySEOMeta(meta, c, hepa)), both("/item-category/hepa", "/zh/item-category/hepa")},
		"English-only term":  {links(p.taxonomySEOMeta(meta, c, doors)), map[string]string{}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: alternates %v, want %v", name, tc.got, tc.want)
		}
	}

	// With one language left there is nothing to link.
	if err := p.repo.db.Model(&Language{}).Where("code = 'zh'").Update("active", false).Error; err != nil {
		t.Fatal(err)
	}
	p = &Plugin{engine: p.engine, repo: NewRepository(p.repo.db), defaultTag: "en"}
	if got := links(p.pageSEOMeta(meta, c, "")); len(got) != 0 {
		t.Errorf("one language: alternates %v", got)
	}
}

// The language switch of a term page goes by the address, which may differ
// from the taxonomy's name.
func TestTranslatedTermPagesUseTheURLPrefix(t *testing.T) {
	p := bilingualArticles(t)
	p.engine.Options = option.NewMemoryStore(map[string]string{taxonomyModeOption("item_cat"): taxonomyModeTranslatedOnly})
	for _, stmt := range []string{
		`INSERT INTO gp_plgn_multilang_taxonomy_translation_groups (id, taxonomy_type) VALUES (1, 'item_cat')`,
		`INSERT INTO gp_plgn_multilang_taxonomy_translations (group_id, taxonomy_id, language_code) VALUES (1, 1, 'en'), (1, 2, 'zh')`,
	} {
		if err := p.repo.db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	if path, matched := p.resolveTaxonomyTranslation("/item-category/hepa", "en", "zh"); !matched || path != "/zh/item-category/doors" {
		t.Errorf("translated path = %q, %v", path, matched)
	}
	if path, matched := p.resolveTaxonomyTranslation("/item_cat/hepa", "en", "zh"); matched {
		t.Errorf("the former address was translated to %q", path)
	}
}
