// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package rewrite

import (
	"testing"

	"github.com/0xmattg/go-press/core/content"
)

func taxonomyPrefixRegistry() *content.Registry {
	registry := content.NewRegistry()
	registry.RegisterTaxonomy(content.TaxonomyDef{Name: "category"})
	registry.RegisterTaxonomy(content.TaxonomyDef{Name: "item_cat", RewriteSlug: "item-category"})
	registry.RegisterType(content.ContentTypeDef{
		Name: "item", HasArchive: true, Rewrite: content.RewriteRule{Slug: "store"}, Taxonomies: []string{"item_cat"},
	})
	registry.RegisterType(content.ContentTypeDef{Name: "inbox", Rewrite: content.RewriteRule{Slug: "inbox"}})
	return registry
}

func TestTaxonomyURLPrefix(t *testing.T) {
	engine := NewEngine(taxonomyPrefixRegistry())
	for _, tc := range []struct{ taxonomy, want string }{
		{"category", "/category/hepa"},
		{"item_cat", "/item-category/hepa"},
		{"unknown", "/unknown/hepa"},
	} {
		if got := engine.BuildTaxonomyURL(tc.taxonomy, "hepa"); got != tc.want {
			t.Errorf("BuildTaxonomyURL(%q) = %q, want %q", tc.taxonomy, got, tc.want)
		}
	}
	// Templates and filters get the taxonomy's name, not the prefix.
	if got := engine.Resolve("/item-category/hepa"); got == nil || got.TaxSlug != "item_cat" || got.TermSlug != "hepa" {
		t.Errorf("Resolve(/item-category/hepa) = %+v", got)
	}
	if got := engine.Resolve("/category/hepa"); got == nil || got.TaxSlug != "category" {
		t.Errorf("Resolve(/category/hepa) = %+v", got)
	}
}

func TestRenamedTaxonomyPath(t *testing.T) {
	registry := taxonomyPrefixRegistry()
	engine := NewEngine(registry)
	for path, want := range map[string]string{
		"/item_cat/hepa":        "/item-category/hepa",
		"/item_cat/hepa/page/2": "/item-category/hepa/page/2",
		"/item_cat":             "",
		"/item_cat/":            "",
		"/item-category/hepa":   "",
		"/category/hepa":        "",
		"/store/hepa":           "",
		"/":                     "",
	} {
		got, renamed := engine.RenamedTaxonomyPath(path)
		if got != want || renamed != (want != "") {
			t.Errorf("RenamedTaxonomyPath(%q) = %q, %v, want %q", path, got, renamed, want)
		}
	}
	// An address that something else uses now is not a former term page.
	registry.RegisterType(content.ContentTypeDef{Name: "collection", HasArchive: true, Rewrite: content.RewriteRule{Slug: "item_cat"}})
	if got, renamed := engine.RenamedTaxonomyPath("/item_cat/hepa"); renamed {
		t.Errorf("a content type's page was sent to %q", got)
	}
}

// Messages from a contact form are stored as content of a type without public
// pages. Opening one in the admin publishes it, and its title is the visitor's
// name, so no address may lead to it.
func TestTypesWithoutPublicRouteHaveNoAddress(t *testing.T) {
	engine := NewEngine(taxonomyPrefixRegistry())
	for _, path := range []string{"/inbox", "/inbox/", "/inbox/page/1", "/inbox/jane-doe"} {
		if got := engine.Resolve(path); got != nil && got.ContentType == "inbox" {
			t.Errorf("Resolve(%q) = %+v, want no inbox page", path, got)
		}
	}
	if got := engine.Resolve("/store"); got == nil || got.ContentType != "item" {
		t.Errorf("Resolve(/store) = %+v", got)
	}
}
