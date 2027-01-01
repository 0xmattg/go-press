// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package rewrite

import (
	"strings"

	"github.com/0xmattg/go-press/core/content"
)

// ResolvedRoute is the normalized result of front-end URL resolution.
//
// BaseTheme uses this value to choose between archive, single, and taxonomy
// rendering paths. It contains only routing metadata; content lookup remains in
// the content repository so plugins can apply request scopes such as language.
type ResolvedRoute struct {
	ContentType string // e.g. "product"
	Slug        string // e.g. "air-shower"
	IsArchive   bool   // true = listing page, false = single item
	IsTaxonomy  bool
	TaxSlug     string // taxonomy name when IsTaxonomy is true, e.g. "product_cat"
	TermSlug    string // term slug when IsTaxonomy is true
	Page        int    // pagination page (0 = not paginated)
}

// Engine resolves and builds public URLs from the active content registry.
//
// The rewrite engine is registry-driven: switching themes can change content
// type archive prefixes without changing router code. It intentionally does not
// hit the database; it only maps path shape to content type, slug, taxonomy, and
// pagination metadata.
type Engine struct {
	registry *content.Registry
}

// NewEngine creates a rewrite engine backed by registry.
func NewEngine(registry *content.Registry) *Engine {
	return &Engine{registry: registry}
}

// Resolve maps a URL path to a content type, slug, and archive flag. Types
// without a public route, such as contact_message, never resolve: their rows
// are for the admin only, whatever their status.
//
// Examples:
//
//	/products        → ContentType="product", IsArchive=true
//	/products/air-shower → ContentType="product", Slug="air-shower"
//	/blog            → ContentType="post", IsArchive=true
//	/blog/my-post    → ContentType="post", Slug="my-post"
func (e *Engine) Resolve(path string) *ResolvedRoute {
	path = strings.TrimPrefix(path, "/")
	path = strings.TrimSuffix(path, "/")
	if path == "" {
		return nil
	}

	parts := strings.SplitN(path, "/", 3)
	prefix := parts[0]

	// Check content type rewrite rules
	for _, typeDef := range e.registry.AllTypes() {
		// Rootless types (pages) have no URL prefix; they resolve only through the
		// flat fallback below. Skipping them here keeps a page's canonical URL at
		// /{slug} and prevents a duplicate /{type-name}/{slug} from resolving.
		if typeDef.Rewrite.Rootless || !typeDef.HasPublicRoute() {
			continue
		}
		if contentTypePrefix(typeDef) != prefix {
			continue
		}

		route := &ResolvedRoute{ContentType: typeDef.Name}
		if len(parts) == 1 {
			// /products → archive
			route.IsArchive = true
		} else {
			// /products/air-shower → single
			route.Slug = parts[1]
			// Check for /page/N on single item — likely pagination
			if len(parts) == 3 && parts[1] == "page" {
				route.IsArchive = true
				route.Page = parsePageNum(parts[2])
			}
		}
		return route
	}

	// Check taxonomy rewrite rules
	if taxDef := e.registry.TaxonomyByURLPrefix(prefix); taxDef != nil && len(parts) > 1 {
		return &ResolvedRoute{
			IsTaxonomy: true,
			TaxSlug:    taxDef.Name,
			TermSlug:   parts[1],
		}
	}

	// Rootless single-page fallback. A single path segment that matched no
	// content-type prefix and no taxonomy may be a root-level page (the core
	// "page" type, or any type declaring Rewrite.Rootless). It is resolved as a
	// single item and the renderer confirms the row exists in the database, so
	// the engine itself stays DB-free and a missing page simply 404s. Only
	// single-segment paths are treated as pages here; nested page paths are not
	// supported in this version.
	if len(parts) == 1 {
		for _, typeDef := range e.registry.AllTypes() {
			if typeDef.Rewrite.Rootless {
				return &ResolvedRoute{ContentType: typeDef.Name, Slug: prefix}
			}
		}
	}

	return nil
}

// BuildURL generates a public path for a content item.
//
// When the content type is unknown, the function falls back to /{type}/{slug}
// so callers can still produce a deterministic path during partial setup or
// migration scenarios.
func (e *Engine) BuildURL(contentType, slug string) string {
	typeDef := e.registry.GetType(contentType)
	if typeDef == nil {
		return "/" + contentType + "/" + slug
	}
	// Rootless types (pages) live at the site root: /{slug}, no type prefix.
	if typeDef.Rewrite.Rootless {
		if slug == "" {
			return "/"
		}
		return "/" + slug
	}
	prefix := contentTypePrefix(typeDef)
	if slug == "" {
		return "/" + prefix
	}
	return "/" + prefix + "/" + slug
}

func contentTypePrefix(typeDef *content.ContentTypeDef) string {
	if typeDef.Rewrite.Slug != "" {
		return typeDef.Rewrite.Slug
	}
	return typeDef.Name
}

// BuildArchiveURL generates the archive URL for a content type.
func (e *Engine) BuildArchiveURL(contentType string) string {
	return e.BuildURL(contentType, "")
}

// BuildTaxonomyURL generates the public archive URL for a taxonomy term, using
// the taxonomy's own URL prefix when it declares one.
func (e *Engine) BuildTaxonomyURL(taxonomy, term string) string {
	if e.registry != nil {
		if def := e.registry.GetTaxonomy(strings.Trim(taxonomy, "/")); def != nil {
			taxonomy = def.URLPrefix()
		}
	}
	return BuildTaxonomyURL(taxonomy, term)
}

// RenamedTaxonomyPath returns the current address of a term page asked for by
// its taxonomy's name instead of its URL prefix, such as /product_cat/filters
// when product_cat pages live under /product-category. ok is false for every
// other path, including one that a content type or another taxonomy claims.
//
// LEGACY(taxonomy-url-prefix): term pages used to start with the taxonomy's
// name. Menus, article links and search engines still hold those addresses, so
// the router answers them with a 301. It only runs for taxonomies that declare
// RewriteSlug, and before the page cache. It costs one registry lookup, so it
// can stay for good; remove it only when no site receives the old addresses.
func (e *Engine) RenamedTaxonomyPath(path string) (string, bool) {
	prefix, rest, found := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !found || strings.Trim(rest, "/") == "" {
		return "", false
	}
	def := e.registry.GetTaxonomy(prefix)
	if def == nil || def.URLPrefix() == prefix || e.registry.TaxonomyByURLPrefix(prefix) != nil {
		return "", false
	}
	for _, typeDef := range e.registry.AllTypes() {
		if typeDef.HasPublicRoute() && !typeDef.Rewrite.Rootless && contentTypePrefix(typeDef) == prefix {
			return "", false
		}
	}
	return "/" + def.URLPrefix() + "/" + rest, true
}

// BuildTaxonomyURL generates a taxonomy term path without requiring an Engine.
// It knows nothing of a taxonomy's own URL prefix, so call the Engine method
// wherever an Engine is available.
func BuildTaxonomyURL(taxonomy, term string) string {
	taxonomy = strings.Trim(taxonomy, "/")
	term = strings.Trim(term, "/")
	if taxonomy == "" {
		return "/"
	}
	if term == "" {
		return "/" + taxonomy
	}
	return "/" + taxonomy + "/" + term
}

func parsePageNum(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 1
		}
		n = n*10 + int(c-'0')
	}
	if n < 1 {
		return 1
	}
	return n
}
