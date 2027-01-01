// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package rewrite

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xmattg/go-press/core/content"
)

func TestSitemapAlternatesMarshal(t *testing.T) {
	set := SitemapURLSet{
		XMLNS:      "http://www.sitemaps.org/schemas/sitemap/0.9",
		XMLNSXhtml: "http://www.w3.org/1999/xhtml",
		URLs: []SitemapURL{{
			Loc: "http://x/products/a",
			Alternates: []SitemapAlternate{
				{Rel: "alternate", HrefLang: "zh", Href: "http://x/products/a"},
				{Rel: "alternate", HrefLang: "en", Href: "http://x/en/products/a"},
			},
		}},
	}
	b, err := xml.MarshalIndent(set, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	t.Log(out)
	if !strings.Contains(out, `xmlns:xhtml="http://www.w3.org/1999/xhtml"`) {
		t.Errorf("missing xmlns:xhtml: %s", out)
	}
	if !strings.Contains(out, `<xhtml:link rel="alternate" hreflang="zh" href="http://x/products/a"`) {
		t.Errorf("missing zh alternate: %s", out)
	}
	if !strings.Contains(out, `<xhtml:link rel="alternate" hreflang="en" href="http://x/en/products/a"`) {
		t.Errorf("missing en alternate: %s", out)
	}
}

func TestGenerateToFileCreatesParentDirectory(t *testing.T) {
	registry := content.NewRegistry()
	sg := NewSitemapGenerator("https://example.com", registry, nil, NewEngine(registry))
	path := filepath.Join(t.TempDir(), "site", "public", "sitemap.xml")

	count, err := sg.GenerateToFile(path)
	if err != nil {
		t.Fatalf("GenerateToFile() error = %v", err)
	}
	if count != 1 {
		t.Fatalf("GenerateToFile() count = %d, want 1", count)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !strings.Contains(string(data), "https://example.com/") {
		t.Fatalf("generated sitemap missing homepage URL: %s", data)
	}
}

// Items of a type without public pages are not listed. Without a repository,
// looking for them would fail.
func TestSitemapSkipsTypesWithoutPublicPages(t *testing.T) {
	registry := content.NewRegistry()
	registry.RegisterType(content.ContentTypeDef{Name: "inbox", Rewrite: content.RewriteRule{Slug: "inbox"}})
	path := filepath.Join(t.TempDir(), "sitemap.xml")
	if count, err := NewSitemapGenerator("https://example.com", registry, nil, NewEngine(registry)).GenerateToFile(path); err != nil || count != 1 {
		t.Fatalf("GenerateToFile() = %d, %v, want only the home page", count, err)
	}
}
