// Sitemap integration for the multi-language plugin.
//
// The core sitemap generator calls the transformer once for every address it
// produces. Each published row, content item or taxonomy term, is already one
// of them, in whatever language it is written, so the transformer only corrects
// that entry: it adds the language prefix and the addresses of the other
// languages. Pages that are not a row, the home page and the archives, and
// terms that all languages share get one extra entry per other language.
//
// alternates.go knows the addresses; the <head> of the same pages uses them too.

package multilang

import (
	"strings"

	"github.com/0xmattg/go-press/core/rewrite"
)

// sitemapTransformer is registered with the core sitemap generator.
func (p *Plugin) sitemapTransformer(entry *rewrite.SitemapEntry) {
	if p == nil || p.repo == nil || p.engine == nil || p.engine.Sitemap == nil {
		return
	}
	langs := p.pageLanguages()
	if len(langs) <= 1 {
		return // nothing to do with one active language
	}

	if entry.ContentID > 0 {
		if record := p.contentLanguageRecord(entry.ContentID); record != nil {
			applyRowAddresses(entry, p.contentAddresses(record, langs), langs, record.LanguageCode)
		} // without a record it is a default-language page with no translations
		return
	}
	if entry.TaxonomyID > 0 && entry.TaxonomyType != "" {
		item, err := p.engine.Taxonomy.GetTaxonomy(entry.TaxonomyID)
		if err != nil {
			return
		}
		addresses := p.taxonomyAddresses(item, langs)
		if p.taxonomyMode(entry.TaxonomyType) == taxonomyModeTranslatedOnly {
			applyRowAddresses(entry, addresses, langs, p.taxonomyLanguage(item.ID, langs[0]))
			return
		}
		applySharedAddresses(entry, addresses, langs)
		return
	}
	path := strings.TrimPrefix(entry.URL.Loc, p.siteURL())
	applySharedAddresses(entry, p.pathAddresses(path, entry.ContentType, langs), langs)
}

// applyRowAddresses corrects the entry of a row that exists in one language.
func applyRowAddresses(entry *rewrite.SitemapEntry, addresses map[string]string, langs []string, lang string) {
	address := addresses[lang]
	if address == "" {
		entry.Skip = true // its language is switched off, or it is not public
		return
	}
	entry.URL.Loc = address
	entry.URL.Alternates = append(entry.URL.Alternates, sitemapAlternates(addresses, langs)...)
}

// applySharedAddresses turns the single entry of a page that exists once into
// one entry per language.
func applySharedAddresses(entry *rewrite.SitemapEntry, addresses map[string]string, langs []string) {
	entry.URL.Alternates = append(entry.URL.Alternates, sitemapAlternates(addresses, langs)...)
	entry.Skip = true
	for _, lang := range langs {
		address := addresses[lang]
		switch {
		case address == "":
		case entry.Skip:
			entry.URL.Loc, entry.Skip = address, false
		default:
			extra := entry.URL
			extra.Loc = address
			entry.Extra = append(entry.Extra, extra)
		}
	}
}

func sitemapAlternates(addresses map[string]string, langs []string) []rewrite.SitemapAlternate {
	links := alternateLinks(addresses, langs)
	if len(links) == 0 {
		return nil
	}
	out := make([]rewrite.SitemapAlternate, len(links))
	for i, link := range links {
		out[i] = rewrite.SitemapAlternate{Rel: "alternate", HrefLang: link.HrefLang, Href: link.Href}
	}
	return out
}
