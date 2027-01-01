// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

package taxonomy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/0xmattg/go-press/core/content"
	"github.com/0xmattg/go-press/pkg/dbprefix"
	"github.com/0xmattg/go-press/pkg/sqlitetest"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func taxonomyTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dbprefix.Set(dbprefix.DefaultPrefix)
	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared&_foreign_keys=1"
	sqlDB, err := sql.Open(sqlitetest.Driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(1)

	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB, WithoutReturning: true}), &gorm.Config{
		DisableAutomaticPing:   true,
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE gp_terms (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, slug TEXT NOT NULL)`,
		`CREATE TABLE gp_taxonomies (id INTEGER PRIMARY KEY AUTOINCREMENT, term_id INTEGER NOT NULL DEFAULT 0, taxonomy TEXT NOT NULL, description TEXT, parent_id INTEGER, count INTEGER DEFAULT 0)`,
		`CREATE TABLE gp_contents (id INTEGER PRIMARY KEY, type TEXT NOT NULL DEFAULT 'post', status TEXT NOT NULL, published_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE gp_term_relationships (content_id INTEGER NOT NULL, taxonomy_id INTEGER NOT NULL, sort_order INTEGER DEFAULT 0, PRIMARY KEY (content_id, taxonomy_id))`,
		`CREATE TABLE gp_test_taxonomy_languages (taxonomy_id INTEGER PRIMARY KEY, language_code TEXT NOT NULL)`,
		`CREATE TABLE gp_test_content_languages (content_id INTEGER PRIMARY KEY, language_code TEXT NOT NULL)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			if strings.Contains(err.Error(), "go-sqlite3 requires cgo") {
				t.Skip("taxonomy repository tests require CGO-backed SQLite")
			}
			t.Fatalf("create test schema: %v", err)
		}
	}
	return db
}

func taxonomyLanguageContext(lang string) context.Context {
	return WithScope(context.Background(), Scope{
		Key: lang,
		Apply: func(db *gorm.DB) *gorm.DB {
			return db.Where("gp_taxonomies.id IN (SELECT taxonomy_id FROM gp_test_taxonomy_languages WHERE language_code = ?)", lang)
		},
	})
}

func taxonomyCommandRuntime(t *testing.T) (*gorm.DB, *CommandService) {
	t.Helper()
	db := taxonomyTestDB(t)
	registry := content.NewRegistry()
	registry.RegisterTaxonomy(content.TaxonomyDef{Name: "category", Hierarchical: true})
	registry.RegisterTaxonomy(content.TaxonomyDef{Name: "tag"})
	commands := NewCommandService(db, registry)
	commands.SetMutationObserver(func(ctx context.Context, mutation Mutation) {
		if mutation.Kind == MutationCreated && mutation.Item != nil && ScopeKey(ctx) != "" {
			if err := db.Exec(`INSERT INTO gp_test_taxonomy_languages (taxonomy_id, language_code) VALUES (?, ?)`, mutation.Item.ID, ScopeKey(ctx)).Error; err != nil {
				t.Fatalf("record taxonomy language: %v", err)
			}
		}
	})
	return db, commands
}

// A slug is unique inside one taxonomy and one language. Terms of different
// taxonomies have different addresses, with and without a language scope.
func TestCommandServiceAllowsSameSlugAcrossScopesButNotInsideOneScope(t *testing.T) {
	_, commands := taxonomyCommandRuntime(t)
	en := &Taxonomy{Taxonomy: "category", Term: Term{Name: "News", Slug: "news"}}
	zh := &Taxonomy{Taxonomy: "category", Term: Term{Name: "新闻", Slug: "news"}}
	if err := commands.Create(taxonomyLanguageContext("en"), en); err != nil {
		t.Fatal(err)
	}
	if err := commands.Create(taxonomyLanguageContext("zh"), zh); err != nil {
		t.Fatalf("cross-language slug was rejected: %v", err)
	}
	for name, ctx := range map[string]context.Context{"zh": taxonomyLanguageContext("zh"), "no scope": context.Background()} {
		duplicate := &Taxonomy{Taxonomy: "category", Term: Term{Name: "重复", Slug: "news"}}
		if err := commands.Create(ctx, duplicate); !errors.Is(err, ErrTaxonomySlugConflict) {
			t.Fatalf("%s: duplicate in one taxonomy: error = %v", name, err)
		}
	}
	tag := &Taxonomy{Taxonomy: "tag", Term: Term{Name: "News", Slug: "news"}}
	if err := commands.Create(context.Background(), tag); err != nil {
		t.Fatalf("the slug of a category was refused for a tag: %v", err)
	}
	if err := commands.Create(context.Background(), &Taxonomy{Taxonomy: "tag", Term: Term{Name: "Again", Slug: "news"}}); !errors.Is(err, ErrTaxonomySlugConflict) {
		t.Fatalf("duplicate tag: error = %v", err)
	}
}

func TestCommandServiceRejectsOutOfScopeRelationshipID(t *testing.T) {
	db, commands := taxonomyCommandRuntime(t)
	en := &Taxonomy{Taxonomy: "category", Term: Term{Name: "News", Slug: "news"}}
	zh := &Taxonomy{Taxonomy: "category", Term: Term{Name: "新闻", Slug: "xinwen"}}
	if err := commands.Create(taxonomyLanguageContext("en"), en); err != nil {
		t.Fatal(err)
	}
	if err := commands.Create(taxonomyLanguageContext("zh"), zh); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO gp_contents (id, status) VALUES (10, 'draft')`).Error; err != nil {
		t.Fatal(err)
	}
	err := commands.SetContentTaxonomies(taxonomyLanguageContext("zh"), 10, []string{"category"}, []uint{en.ID})
	if !errors.Is(err, ErrInvalidTaxonomySelection) {
		t.Fatalf("out-of-scope relationship error = %v", err)
	}
	var count int64
	if err := db.Model(&TermRelationship{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("rejected relationship persisted: count=%d err=%v", count, err)
	}
}

func TestCommandServiceKeepsHierarchyInsideLanguageScope(t *testing.T) {
	_, commands := taxonomyCommandRuntime(t)
	enParent := &Taxonomy{Taxonomy: "category", Term: Term{Name: "Parent", Slug: "parent"}}
	zhParent := &Taxonomy{Taxonomy: "category", Term: Term{Name: "父级", Slug: "fuji"}}
	if err := commands.Create(taxonomyLanguageContext("en"), enParent); err != nil {
		t.Fatal(err)
	}
	if err := commands.Create(taxonomyLanguageContext("zh"), zhParent); err != nil {
		t.Fatal(err)
	}
	child := &Taxonomy{
		Taxonomy: "category", ParentID: &zhParent.ID, Description: "中文描述",
		Term: Term{Name: "子级", Slug: "ziji"},
	}
	if err := commands.Create(taxonomyLanguageContext("zh"), child); err != nil {
		t.Fatal(err)
	}
	child.ParentID = &enParent.ID
	if err := commands.Update(taxonomyLanguageContext("zh"), "category", child); !errors.Is(err, ErrInvalidTaxonomyParent) {
		t.Fatalf("cross-language parent error = %v", err)
	}
	zhParent.ParentID = &child.ID
	if err := commands.Update(taxonomyLanguageContext("zh"), "category", zhParent); !errors.Is(err, ErrInvalidTaxonomyParent) {
		t.Fatalf("hierarchy cycle error = %v", err)
	}
	tag := &Taxonomy{Taxonomy: "tag", ParentID: &zhParent.ID, Term: Term{Name: "标签", Slug: "biaoqian"}}
	if err := commands.Create(taxonomyLanguageContext("zh"), tag); !errors.Is(err, ErrInvalidTaxonomyParent) {
		t.Fatalf("non-hierarchical parent error = %v", err)
	}
}

func TestContentReferenceCountsUsesCurrentActiveRelationships(t *testing.T) {
	db := taxonomyTestDB(t)
	for _, stmt := range []string{
		`INSERT INTO gp_taxonomies (id, taxonomy) VALUES (1, 'category'), (2, 'category'), (3, 'category'), (4, 'tag')`,
		`INSERT INTO gp_contents (id, status, deleted_at) VALUES
			(10, 'published', NULL),
			(11, 'draft', NULL),
			(12, 'archived', NULL),
			(13, 'trash', NULL),
			(14, 'published', '2026-08-01 00:00:00')`,
		`INSERT INTO gp_term_relationships (content_id, taxonomy_id) VALUES
			(10, 1), (11, 1), (12, 2), (13, 1), (14, 1), (10, 4)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("seed taxonomy references: %v", err)
		}
	}

	counts, err := NewRepository(db).ContentReferenceCounts("category")
	if err != nil {
		t.Fatal(err)
	}
	if got := counts[1]; got != 2 {
		t.Fatalf("category 1 count = %d, want published + draft = 2", got)
	}
	if got := counts[2]; got != 1 {
		t.Fatalf("category 2 count = %d, want archived reference = 1", got)
	}
	if got := counts[3]; got != 0 {
		t.Fatalf("unreferenced category count = %d, want 0", got)
	}
	if _, ok := counts[4]; ok {
		t.Fatal("tag count leaked into category aggregate")
	}
}

// publicTaxonomyFixture creates three English categories, one Chinese category
// and an English tag, and attaches them to the published posts 1 and 2. The
// stored counts are wrong on purpose.
func publicTaxonomyFixture(t *testing.T) (*gorm.DB, *Repository) {
	t.Helper()
	db := taxonomyTestDB(t)
	for _, stmt := range []string{
		`INSERT INTO gp_terms (id, name, slug) VALUES (1, 'Beta', 'beta'), (2, 'Alpha', 'alpha'), (3, '新闻', 'xinwen'), (4, 'Hot', 'hot'), (5, 'Empty', 'empty')`,
		`INSERT INTO gp_taxonomies (id, term_id, taxonomy, description, count) VALUES (1, 1, 'category', 'b', 5), (2, 2, 'category', 'a', 0), (3, 3, 'category', '', 7), (4, 4, 'tag', '', 1), (5, 5, 'category', '', 9)`,
		`INSERT INTO gp_test_taxonomy_languages (taxonomy_id, language_code) VALUES (1, 'en'), (2, 'en'), (3, 'zh'), (4, 'en'), (5, 'en')`,
		`INSERT INTO gp_contents (id, status) VALUES (1, 'published'), (2, 'published')`,
		`INSERT INTO gp_term_relationships (content_id, taxonomy_id, sort_order) VALUES (1, 2, 1), (1, 1, 0), (1, 3, 0), (1, 4, 0), (2, 2, 0)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	return db, NewRepository(db)
}

func TestContentTaxonomiesForIDsGroupsScopedRowsInRelationshipOrder(t *testing.T) {
	db, repo := publicTaxonomyFixture(t)
	queries := 0
	if err := db.Callback().Row().After("gorm:row").Register("count_relation_rows", func(*gorm.DB) { queries++ }); err != nil {
		t.Fatal(err)
	}
	got, err := repo.ContentTaxonomiesForIDsContext(taxonomyLanguageContext("en"), []uint{1, 2, 3}, []string{"category"})
	if err != nil {
		t.Fatal(err)
	}
	if queries != 1 {
		t.Fatalf("ran %d queries, want 1", queries)
	}
	slugs := func(items []Taxonomy) []string {
		out := []string{}
		for _, item := range items {
			out = append(out, item.Term.Slug)
		}
		return out
	}
	// Content 1: sort_order puts beta (0) before alpha (1); the Chinese
	// category is out of scope and the tag is not a requested taxonomy.
	if s := strings.Join(slugs(got[1]), ","); s != "beta,alpha" {
		t.Fatalf("content 1 = %s, want beta,alpha", s)
	}
	if s := strings.Join(slugs(got[2]), ","); s != "alpha" {
		t.Fatalf("content 2 = %s, want alpha", s)
	}
	if len(got[3]) != 0 {
		t.Fatalf("content 3 = %v, want none", got[3])
	}
	first := got[1][0]
	if first.ID != 1 || first.TermID != 1 || first.Taxonomy != "category" || first.Description != "b" || first.Count != 5 || first.Term.Name != "Beta" {
		t.Fatalf("row fields not filled: %+v", first)
	}

	all, err := repo.ContentTaxonomiesForIDsContext(taxonomyLanguageContext("en"), []uint{1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(slugs(all[1]), ","); s != "beta,hot,alpha" {
		t.Fatalf("all taxonomies of content 1 = %s, want beta,hot,alpha", s)
	}
}

func TestListPublicContextBoundsOrdersAndHidesEmpty(t *testing.T) {
	_, repo := publicTaxonomyFixture(t)
	ctx := taxonomyLanguageContext("en")
	names := func(items []Taxonomy) string {
		out := []string{}
		for _, item := range items {
			out = append(out, item.Term.Name)
		}
		return strings.Join(out, ",")
	}

	byCount, err := repo.ListPublicContext(ctx, "category", PublicOrderCount, 50, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(byCount); got != "Alpha,Beta,Empty" {
		t.Fatalf("by count = %s", got)
	}
	byName, err := repo.ListPublicContext(ctx, "category", PublicOrderName, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(byName); got != "Alpha,Beta" {
		t.Fatalf("by name, limit 2, hide empty = %s", got)
	}
	if _, err := repo.ListPublicContext(ctx, "category", "random()", 5, false); err == nil {
		t.Fatal("unknown order was accepted")
	}
	if _, err := repo.ListPublicContext(ctx, "category", PublicOrderCount, 0, false); err == nil {
		t.Fatal("zero limit was accepted")
	}
}

// countsOf formats rows as "Name(count)" in their order.
func countsOf(items []Taxonomy) string {
	out := []string{}
	for _, item := range items {
		out = append(out, fmt.Sprintf("%s(%d)", item.Term.Name, item.Count))
	}
	return strings.Join(out, ",")
}

// Counts follow every kind of change to the contents without anything updating
// them, including a publish time that is reached with no write at all.
func TestListsCountWhatVisitorsCanOpen(t *testing.T) {
	db, repo := publicTaxonomyFixture(t)
	ctx := taxonomyLanguageContext("en")
	run := func(sql string, args ...interface{}) {
		t.Helper()
		if err := db.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	run(`INSERT INTO gp_contents (id, status, published_at, deleted_at) VALUES
		(3, 'draft', NULL, NULL), (4, 'trash', NULL, NULL), (5, 'published', NULL, '2026-08-01 00:00:00'), (6, 'archived', NULL, NULL)`)
	run(`INSERT INTO gp_contents (id, status, published_at) VALUES (7, 'published', ?), (8, 'published', ?)`, now.Add(time.Hour), now.Add(-time.Hour))
	run(`INSERT INTO gp_term_relationships (content_id, taxonomy_id) VALUES (3, 1), (4, 1), (5, 1), (6, 1), (7, 1), (8, 5)`)

	for _, step := range []struct {
		name, change, all, nonEmpty string
	}{
		{"hidden contents do not count; equal counts go by ID", "", "Alpha(2),Beta(1),Empty(1)", "Alpha(2),Beta(1),Empty(1)"},
		{"publish", `UPDATE gp_contents SET status = 'published' WHERE id IN (3, 6)`, "Beta(3),Alpha(2),Empty(1)", "Beta(3),Alpha(2),Empty(1)"},
		{"publish time reached", `UPDATE gp_contents SET published_at = '2026-01-01 00:00:00' WHERE id = 7`, "Beta(4),Alpha(2),Empty(1)", "Beta(4),Alpha(2),Empty(1)"},
		{"take down", `UPDATE gp_contents SET status = 'draft' WHERE id IN (3, 6, 7)`, "Alpha(2),Beta(1),Empty(1)", "Alpha(2),Beta(1),Empty(1)"},
		{"delete the only post", `UPDATE gp_contents SET deleted_at = '2026-08-01 00:00:00' WHERE id = 8`, "Alpha(2),Beta(1),Empty(0)", "Alpha(2),Beta(1)"},
		{"move a post to another category", `UPDATE gp_term_relationships SET taxonomy_id = 5 WHERE content_id = 1 AND taxonomy_id = 1`, "Alpha(2),Empty(1),Beta(0)", "Alpha(2),Empty(1)"},
	} {
		if step.change != "" {
			run(step.change)
		}
		listed, err := repo.ListByTaxonomyContext(ctx, "category")
		if err != nil {
			t.Fatal(err)
		}
		if got := countsOf(listed); got != step.all {
			t.Errorf("%s: list = %s, want %s", step.name, got, step.all)
		}
		public, err := repo.ListPublicContext(ctx, "category", PublicOrderCount, 50, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := countsOf(public); got != step.nonEmpty {
			t.Errorf("%s: non-empty = %s, want %s", step.name, got, step.nonEmpty)
		}
	}
	if items, err := repo.ListByTaxonomy("tag"); err != nil || countsOf(items) != "Hot(1)" || items[0].TermID != 4 || items[0].Taxonomy != "tag" {
		t.Fatalf("tags without a scope = %+v, %v", items, err)
	}
}

// A category that all languages share counts only the posts of the language of
// the page. The scope names its column "id" without a table, which must stay
// unambiguous.
func TestListsCountInsideTheContentScope(t *testing.T) {
	db, repo := publicTaxonomyFixture(t)
	if err := db.Exec(`INSERT INTO gp_test_content_languages (content_id, language_code) VALUES (1, 'en'), (2, 'zh')`).Error; err != nil {
		t.Fatal(err)
	}
	for lang, want := range map[string]string{"en": "Alpha(1),Beta(1),新闻(1)", "zh": "Alpha(1)", "fr": ""} {
		ctx := content.WithContentScope(context.Background(), func(db *gorm.DB) *gorm.DB {
			return db.Where("id IN (SELECT content_id FROM gp_test_content_languages WHERE language_code = ?)", lang)
		})
		items, err := repo.WithContext(ctx).ListPublicContext(nil, "category", PublicOrderName, 50, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := countsOf(items); got != want {
			t.Errorf("%s = %s, want %s", lang, got, want)
		}
	}
}

func TestListPublicForTypesCountsOnlyThoseTypes(t *testing.T) {
	db, repo := publicTaxonomyFixture(t)
	if err := db.Exec(`UPDATE gp_contents SET type = 'retired' WHERE id = 2`).Error; err != nil {
		t.Fatal(err)
	}
	ctx := taxonomyLanguageContext("en")
	for _, tc := range []struct {
		types []string
		want  string
	}{
		{[]string{"post"}, "Beta(1),Alpha(1),Empty(0)"},
		{[]string{"post", "retired"}, "Alpha(2),Beta(1),Empty(0)"},
		{nil, "Beta(0),Alpha(0),Empty(0)"},
	} {
		items, err := repo.ListPublicForTypesContext(ctx, tc.types, "category", PublicOrderCount, 50, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := countsOf(items); got != tc.want {
			t.Errorf("types %v = %s, want %s", tc.types, got, tc.want)
		}
	}
}
