// The addresses of one page in each language. The sitemap and the
// <link rel="alternate" hreflang> tags of the page itself both come from here,
// because search engines ignore the pair when the two disagree.

package multilang

import (
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	contentPkg "github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/core/rewrite"
	"github.com/0xmattg/go-press/core/taxonomy"
)

// pageLanguages returns the codes of the active languages, the default first.
func (p *Plugin) pageLanguages() []string {
	active, err := p.repo.ActiveLanguages()
	if err != nil {
		return nil
	}
	defLang := p.getDefaultLang()
	codes := []string{defLang}
	for _, lang := range active {
		if lang.Code != defLang {
			codes = append(codes, lang.Code)
		}
	}
	return codes
}

func (p *Plugin) siteURL() string {
	return strings.TrimRight(p.engine.Sitemap.SiteURL(), "/")
}

// pageAddress makes the absolute address of a path in a language.
func (p *Plugin) pageAddress(lang, defLang, path string) string {
	if lang == defLang {
		return p.siteURL() + path
	}
	return p.siteURL() + "/" + lang + path
}

// contentLanguageRecord returns the language and translation group of an item,
// or nil. An item without a record is in the default language.
func (p *Plugin) contentLanguageRecord(contentID uint) *Translation {
	record, err := p.repo.GetTranslation(contentID)
	if err != nil {
		return nil
	}
	return record
}

// contentAddresses returns the public items of a translation group, the given
// one included, by language. langs holds the active languages, the default
// first.
func (p *Plugin) contentAddresses(record *Translation, langs []string) map[string]string {
	if record == nil {
		return nil
	}
	group, err := p.repo.GetTranslationsByTrid(record.Trid)
	if err != nil {
		return nil
	}
	now := time.Now()
	addresses := make(map[string]string, len(group))
	for _, member := range group {
		if !slices.Contains(langs, member.LanguageCode) {
			continue
		}
		item, err := p.engine.Content.FindByID(member.ContentID)
		if err != nil || !item.IsPublic(now) {
			continue
		}
		addresses[member.LanguageCode] = p.pageAddress(member.LanguageCode, langs[0], p.engine.Rewrite.BuildURL(item.Type, item.Slug))
	}
	return addresses
}

// taxonomyLanguage returns the language of a term that is translated
// separately.
func (p *Plugin) taxonomyLanguage(taxonomyID uint, defLang string) string {
	if link, err := p.repo.GetTaxonomyTranslation(taxonomyID); err == nil {
		return link.LanguageCode
	}
	return defLang
}

// taxonomyAddresses returns a term page by language, leaving out the languages
// in which it has nothing to list.
func (p *Plugin) taxonomyAddresses(item *taxonomy.Taxonomy, langs []string) map[string]string {
	terms := make(map[string]*taxonomy.Taxonomy, len(langs))
	if p.taxonomyMode(item.Taxonomy) != taxonomyModeTranslatedOnly {
		for _, lang := range langs {
			terms[lang] = item
		}
	} else if link, err := p.repo.GetTaxonomyTranslation(item.ID); err != nil {
		terms[langs[0]] = item
	} else if siblings, err := p.repo.GetTaxonomyTranslationsByGroup(link.GroupID); err == nil {
		for _, sibling := range siblings {
			target, err := p.engine.Taxonomy.GetTaxonomy(sibling.TaxonomyID)
			if err == nil && target.Taxonomy == item.Taxonomy && slices.Contains(langs, sibling.LanguageCode) {
				terms[sibling.LanguageCode] = target
			}
		}
	}
	addresses := make(map[string]string, len(terms))
	for lang, term := range terms {
		if p.hasPublicContent(lang, func(q *contentPkg.ContentQuery) { q.TaxonomyID(term.ID) }) {
			addresses[lang] = p.siteURL() + p.prefixedTaxonomyPath(lang, term.Taxonomy, term.Term.Slug)
		}
	}
	return addresses
}

// pathAddresses returns a page that has the same path in every language: the
// home page, or the archive of contentType. An archive is left out in the
// languages in which it is empty, except the default one.
func (p *Plugin) pathAddresses(path, contentType string, langs []string) map[string]string {
	addresses := make(map[string]string, len(langs))
	for _, lang := range langs {
		if contentType != "" && lang != langs[0] && !p.hasPublicContent(lang, func(q *contentPkg.ContentQuery) { q.Type(contentType) }) {
			continue
		}
		addresses[lang] = p.pageAddress(lang, langs[0], path)
	}
	return addresses
}

// hasPublicContent reports whether visitors of a language can open at least
// one item that matches the filter. It counts the page as in use when the
// query fails: a missing language link is harder to notice than a spare one.
func (p *Plugin) hasPublicContent(lang string, filter func(*contentPkg.ContentQuery)) bool {
	c := &gin.Context{}
	p.registerLangContentScope(c, lang)
	query := p.engine.Content.QueryContext(contentPkg.RequestContext(c)).Published()
	filter(query)
	count, err := query.Count()
	return err != nil || count > 0
}

// alternateLinks lists the addresses in the order of langs, the default
// language first, and repeats that one as x-default. A page in one language
// has no alternates.
func alternateLinks(addresses map[string]string, langs []string) []rewrite.SEOAlternate {
	if len(addresses) < 2 {
		return nil
	}
	links := make([]rewrite.SEOAlternate, 0, len(addresses)+1)
	for _, lang := range langs {
		if address := addresses[lang]; address != "" {
			links = append(links, rewrite.SEOAlternate{HrefLang: lang, Href: address})
		}
	}
	if address := addresses[langs[0]]; address != "" {
		links = append(links, rewrite.SEOAlternate{HrefLang: "x-default", Href: address})
	}
	return links
}

// contentSEOMeta, pageSEOMeta and taxonomySEOMeta add the other languages of
// the page to its <head>.
func (p *Plugin) contentSEOMeta(value interface{}, args ...interface{}) interface{} {
	if len(args) == 0 {
		return value
	}
	item, _ := args[0].(*contentPkg.Content)
	if item == nil {
		return value
	}
	return p.withAlternates(value, func(langs []string) map[string]string {
		return p.contentAddresses(p.contentLanguageRecord(item.ID), langs)
	})
}

func (p *Plugin) pageSEOMeta(value interface{}, args ...interface{}) interface{} {
	if len(args) < 2 {
		return value
	}
	contentType, ok := args[1].(string)
	if !ok {
		return value
	}
	return p.withAlternates(value, func(langs []string) map[string]string {
		path := "/"
		if contentType != "" {
			path = p.engine.Rewrite.BuildArchiveURL(contentType)
		}
		return p.pathAddresses(path, contentType, langs)
	})
}

func (p *Plugin) taxonomySEOMeta(value interface{}, args ...interface{}) interface{} {
	if len(args) < 2 {
		return value
	}
	item, _ := args[1].(*taxonomy.Taxonomy)
	if item == nil {
		return value
	}
	return p.withAlternates(value, func(langs []string) map[string]string {
		return p.taxonomyAddresses(item, langs)
	})
}

func (p *Plugin) withAlternates(value interface{}, addresses func(langs []string) map[string]string) interface{} {
	meta, ok := value.(rewrite.SEOMeta)
	if !ok || p == nil || p.repo == nil || p.engine == nil || p.engine.Sitemap == nil || p.engine.Rewrite == nil {
		return value
	}
	langs := p.pageLanguages()
	if len(langs) < 2 {
		return meta
	}
	if links := alternateLinks(addresses(langs), langs); len(links) > 0 {
		meta.Alternates = links
	}
	return meta
}
