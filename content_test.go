package content_test

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	laravel "go.laravel.com"
	"go.laravel.com/config"

	"github.com/kitze/laravel-go-content"
)

const postOne = `---
title: Launching Laravel Go 0.2 & Beyond
date: 2026-04-10
updated: 2026-04-12
author: Kitze
description: Zero-latency embedded Markdown & batteries-included packages.
tags: ["Go", "Laravel", "Release", "go"]
category: engineering
cover: /images/launch.png
featured: true
version: "0.2.0"
---

We are shipping **Laravel Go** with embedded content collections and https://go.laravel.com autolinks.

<!-- more -->

## Why Embedded Markdown?

| Metric | Runtime Disk | Embedded FS |
| --- | --- | --- |
| Latency | ~1ms | <1µs |
| Deploys | External assets | Single binary |

- [x] GFM tables and task lists
- [x] Footnotes[^note]
- [ ] ~~Legacy bundler~~

## Code Sample

` + "```go" + `
func Greet(name string) string {
    return "Hello, " + name + "]]>!"
}
` + "```" + `

## Code Sample

Duplicate headings automatically get deduplicated anchors.

[^note]: Compiled once at boot via goldmark.
`

const postTwo = `---
title: Shipping Faster With Zero To Shipped
date: 2026-03-20
author:
  name: Alex Rivera
  handle: "@alex"
description: How we migrated our SaaS boilerplate to Go and Inertia.
published: true
tags: ["Laravel", "SaaS"]
category: guides
image: https://cdn.example.com/zts.webp
---

Shipping a SaaS shouldn't mean gluing twenty microservices together.

## Architecture

Everything compiles into one fast binary with SSR-friendly Inertia pages.
`

const postDraft = `---
title: Secret Roadmap Draft
slug: secret-roadmap
date: 2026-05-01
description: Unpublished draft post.
draft: true
tags: ["Roadmap", "Go"]
category: engineering
---

Top secret notes that must never leak into production or feeds.
`

const postPublishedFalse = `---
title: Legacy Unpublished Post
date: 2026-02-01
description: Uses ZTS published=false convention.
published: false
tags: ["Legacy"]
---

Also treated as a draft.
`

func sampleFS() fstest.MapFS {
	return fstest.MapFS{
		"launching-laravel-go.mdx": {Data: []byte(postOne)},
		"shipping-faster.md":       {Data: []byte(postTwo)},
		"roadmap.md":               {Data: []byte(postDraft)},
		"legacy-hidden.mdx":        {Data: []byte(postPublishedFalse)},
		".hidden.md":               {Data: []byte(postDraft)},
		".drafts/ignored.md":       {Data: []byte(postDraft)},
	}
}

func assertValidXML(t *testing.T, raw string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(raw))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("invalid XML: %v\n---XML---\n%s", err, raw)
		}
	}
}

func TestLoadFSFrontmatterGFMTOCExcerptAndSecurity(t *testing.T) {
	t.Parallel()

	col, err := content.LoadFS(sampleFS())
	if err != nil {
		t.Fatalf("LoadFS: %v", err)
	}
	if col.Len() != 4 || len(col.Published()) != 2 || len(col.Drafts()) != 2 {
		t.Fatalf("counts: total=%d pub=%d drafts=%d", col.Len(), len(col.Published()), len(col.Drafts()))
	}

	post, ok := col.GetPublished("launching-laravel-go")
	if !ok {
		t.Fatalf("expected published post launching-laravel-go")
	}
	if post.Title != "Launching Laravel Go 0.2 & Beyond" || post.Author != "Kitze" || post.Category != "engineering" || post.Cover != "/images/launch.png" {
		t.Fatalf("unexpected frontmatter: %+v", post.Frontmatter)
	}
	if len(post.Tags) != 3 {
		t.Fatalf("expected case-insensitive deduplicated tags (3), got %v", post.Tags)
	}
	if post.Extra["featured"] != true || post.Extra["version"] != "0.2.0" {
		t.Fatalf("unexpected extra: %+v", post.Extra)
	}

	// GFM features + unique deduplicated heading IDs + TOC.
	for _, want := range []string{
		"<table>",
		"<del>Legacy bundler</del>",
		`type="checkbox"`,
		`https://go.laravel.com`,
		`class="language-go"`,
		`<h2 id="why-embedded-markdown">`,
		`<h2 id="code-sample">`,
		`<h2 id="code-sample-2">`,
	} {
		if !strings.Contains(post.HTML, want) {
			t.Fatalf("HTML missing %q:\n%s", want, post.HTML)
		}
	}
	if len(post.TOC) != 3 || post.TOC[0].ID != "why-embedded-markdown" || post.TOC[1].ID != "code-sample" || post.TOC[2].ID != "code-sample-2" {
		t.Fatalf("unexpected TOC: %+v", post.TOC)
	}
	if post.WordCount < 20 || post.ReadingTimeMinutes < 1 {
		t.Fatalf("wordCount=%d readingTime=%d", post.WordCount, post.ReadingTimeMinutes)
	}
	if !strings.Contains(post.Excerpt, "Laravel Go") || strings.Contains(post.Excerpt, "Duplicate headings") {
		t.Fatalf("explicit <!-- more --> excerpt failed: %q", post.Excerpt)
	}

	// Author object + image alias + Laravel Head metadata.
	post2, ok := col.GetPublished("shipping-faster")
	if !ok || post2.Author != "Alex Rivera" || post2.Cover != "https://cdn.example.com/zts.webp" {
		t.Fatalf("post2 = %+v", post2)
	}
	h := post2.Head("https://example.com/blog/shipping-faster")
	if h.Title != post2.Title || h.Type != "article" || len(h.Images) != 1 {
		t.Fatalf("unexpected head.Head: %+v", h)
	}

	// Drafts hidden from GetPublished, visible in Get.
	if _, ok := col.GetPublished("secret-roadmap"); ok {
		t.Fatalf("draft should not be returned by GetPublished")
	}
	if _, ok := col.Get("secret-roadmap"); !ok {
		t.Fatalf("draft should be returned by Get")
	}

	// XSS protection by default: raw <script> omitted and javascript: neutralized.
	xssDoc, err := content.ParseDocument("xss.md", "---\ntitle: Safe\n---\nHello <script>alert(1)</script> [click](javascript:alert(1))")
	if err != nil {
		t.Fatalf("ParseDocument xss: %v", err)
	}
	if strings.Contains(xssDoc.HTML, "<script>") || strings.Contains(xssDoc.HTML, "javascript:") {
		t.Fatalf("unsafe HTML leaked: %s", xssDoc.HTML)
	}

	// Duplicate slug detection.
	_, dupErr := content.LoadEmbedded([]content.EmbeddedEntry{
		{SourcePath: "a.md", Content: "---\ntitle: A\nslug: same\n---\nOne"},
		{SourcePath: "b.md", Content: "---\ntitle: B\nslug: same\n---\nTwo"},
	})
	if !errors.Is(dupErr, content.ErrDuplicateSlug) {
		t.Fatalf("expected ErrDuplicateSlug, got %v", dupErr)
	}

	// Typographer option transforms smart quotes and dashes.
	typOpts := content.DefaultRenderOptions()
	typOpts.Typographer = true
	typDoc, err := content.ParseDocument("typo.md", "---\ntitle: Typo\n---\n\"Hello\" --- world...", typOpts)
	if err != nil {
		t.Fatalf("ParseDocument typographer: %v", err)
	}
	if !strings.Contains(typDoc.HTML, "&ldquo;") || !strings.Contains(typDoc.HTML, "&mdash;") {
		t.Fatalf("typographer output missing smart punctuation: %s", typDoc.HTML)
	}
}

func TestSearchFilteringPaginationAdjacentRelatedAndFeeds(t *testing.T) {
	t.Parallel()

	col, err := content.LoadFS(sampleFS())
	if err != nil {
		t.Fatalf("LoadFS: %v", err)
	}

	// Newest-first + adjacent navigation.
	pub := col.Published()
	if pub[0].Slug != "launching-laravel-go" || pub[1].Slug != "shipping-faster" {
		t.Fatalf("unexpected published order: %q, %q", pub[0].Slug, pub[1].Slug)
	}
	adj := col.Adjacent("launching-laravel-go")
	if adj.Next != nil || adj.Previous == nil || adj.Previous.Slug != "shipping-faster" {
		t.Fatalf("unexpected adjacent: %+v", adj)
	}

	// Tag, category, related, and multi-term search (drafts excluded).
	if len(col.ByTag("laravel")) != 2 || len(col.ByTag("go")) != 1 || len(col.ByCategory("GUIDES")) != 1 {
		t.Fatalf("unexpected tag/category filter counts")
	}
	rel := col.Related("launching-laravel-go", 5)
	if len(rel) != 1 || rel[0].Slug != "shipping-faster" {
		t.Fatalf("unexpected related: %+v", rel)
	}
	hits := col.Search("inertia boilerplate")
	if len(hits) != 1 || hits[0].Slug != "shipping-faster" {
		t.Fatalf("unexpected search hits: %+v", hits)
	}
	if len(col.Search("roadmap")) != 0 {
		t.Fatalf("draft leaked into search results")
	}

	// BrowseQuery clamping + facets.
	br := col.Browse(content.BrowseQuery{Tag: "laravel", Page: 99, PerPage: 1})
	if br.Page != 2 || br.PageCount != 2 || br.ActiveTag != "Laravel" || len(br.Items) != 1 || br.Items[0].Slug != "shipping-faster" {
		t.Fatalf("unexpected browse result: %+v", br)
	}

	// RSS 2.0 XML validation (escaping &, CDATA ]]> splitting, RFC1123Z date, draft exclusion).
	rssCfg := content.DefaultFeedConfig(
		"Zero To Shipped & Co",
		"https://zerotoshipped.com",
		"/blog",
		"https://zerotoshipped.com/rss.xml",
		"Engineering <updates> & releases.",
	)
	rssCfg.DefaultAuthor = "Kitze"
	rssCfg.Copyright = "Copyright 2026 Kitze"

	rssXML, err := col.ToRSS(rssCfg)
	if err != nil {
		t.Fatalf("ToRSS: %v", err)
	}
	assertValidXML(t, rssXML)
	if !strings.Contains(rssXML, "Launching Laravel Go 0.2 &amp; Beyond") ||
		!strings.Contains(rssXML, "<![CDATA[") ||
		!strings.Contains(rssXML, "<pubDate>Fri, 10 Apr 2026 00:00:00 +0000</pubDate>") ||
		strings.Contains(rssXML, "Secret Roadmap Draft") {
		t.Fatalf("unexpected RSS XML:\n%s", rssXML)
	}

	// Verify CDATA ]]> boundary splitting produces strictly valid XML even with raw ]]> in HTML.
	cdataDoc := &content.Document{
		Frontmatter: content.Frontmatter{Title: "CDATA Edge", Slug: "cdata-edge", Date: "2026-04-10"},
		HTML:        "<p>literal ]]> sequence</p>",
	}
	cdataRSS, err := content.RenderRSS([]*content.Document{cdataDoc}, rssCfg)
	if err != nil {
		t.Fatalf("RenderRSS CDATA: %v", err)
	}
	assertValidXML(t, cdataRSS)
	if !strings.Contains(cdataRSS, "]]]]><![CDATA[>") {
		t.Fatalf("expected split CDATA sequence in RSS XML:\n%s", cdataRSS)
	}

	// Atom 1.0 XML validation (RFC3339 date, XML escaping, draft exclusion).
	atomCfg := content.DefaultFeedConfig(
		"Zero To Shipped & Co",
		"https://zerotoshipped.com",
		"/blog",
		"https://zerotoshipped.com/atom.xml",
		"Engineering <updates> & releases.",
	)
	atomCfg.DefaultAuthor = "Kitze"
	atomXML, err := col.ToAtom(atomCfg)
	if err != nil {
		t.Fatalf("ToAtom: %v", err)
	}
	assertValidXML(t, atomXML)
	if !strings.Contains(atomXML, "<updated>2026-04-12T00:00:00Z</updated>") ||
		!strings.Contains(atomXML, "https://zerotoshipped.com/blog/shipping-faster") ||
		strings.Contains(atomXML, "Secret Roadmap Draft") {
		t.Fatalf("unexpected Atom XML:\n%s", atomXML)
	}

	// Sitemap entries.
	entries, err := col.SitemapEntries("https://zerotoshipped.com", "/blog")
	if err != nil || len(entries) != 2 || entries[0].Loc != "https://zerotoshipped.com/blog/launching-laravel-go" || entries[0].Image != "https://zerotoshipped.com/images/launch.png" {
		t.Fatalf("unexpected sitemap entries: %+v (%v)", entries, err)
	}
}

func TestLaravelPackageProdDraftExclusionAndFeedRoutes(t *testing.T) {
	t.Parallel()

	feedCfg := content.DefaultFeedConfig(
		"Test Blog",
		"https://example.com",
		"/blog",
		"https://example.com/rss.xml",
		"Product updates",
	)

	// Production environment MUST exclude drafts even if CONTENT_INCLUDE_DRAFTS=true!
	env := config.NewEnv(map[string]string{
		"APP_ENV":                     "production",
		"APP_URL":                     "https://example.com",
		"APP_KEY":                     "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"CONTENT_INCLUDE_DRAFTS":      "true",
		"CONTENT_FEED_CACHE_TTL_SECS": "600",
	})
	app, err := laravel.New(laravel.Options{
		Config: config.FromEnv(env),
		Env:    env,
		Packages: []laravel.Package{
			content.New(func(cfg *content.Config) {
				cfg.FS = sampleFS()
				cfg.Feed = &feedCfg
				cfg.FeedCacheTTL = 10 * time.Minute
			}),
		},
	})
	if err != nil {
		t.Fatalf("laravel.New: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })

	engine := content.From(app.Context(context.Background()))
	if engine.IncludeDrafts() {
		t.Fatalf("expected IncludeDrafts() == false in production")
	}
	if len(engine.List()) != 2 {
		t.Fatalf("expected 2 published posts in prod, got %d", len(engine.List()))
	}
	if _, ok := engine.Get("secret-roadmap"); ok {
		t.Fatalf("draft leaked in production Get")
	}

	// GET /rss.xml returns valid RSS XML + strong ETag; If-None-Match returns 304 Not Modified!
	rssRec := httptest.NewRecorder()
	app.ServeHTTP(rssRec, httptest.NewRequest(http.MethodGet, "/rss.xml", nil))
	if rssRec.Code != http.StatusOK {
		t.Fatalf("GET /rss.xml status = %d, body=%s", rssRec.Code, rssRec.Body.String())
	}
	if ct := rssRec.Header().Get("Content-Type"); ct != "application/rss+xml; charset=utf-8" {
		t.Fatalf("RSS Content-Type = %q", ct)
	}
	etag := rssRec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header on /rss.xml")
	}
	assertValidXML(t, rssRec.Body.String())

	condRec := httptest.NewRecorder()
	condReq := httptest.NewRequest(http.MethodGet, "/rss.xml", nil)
	condReq.Header.Set("If-None-Match", etag)
	app.ServeHTTP(condRec, condReq)
	if condRec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET /rss.xml status = %d, want 304", condRec.Code)
	}

	// GET /atom.xml returns valid Atom 1.0 XML!
	atomRec := httptest.NewRecorder()
	app.ServeHTTP(atomRec, httptest.NewRequest(http.MethodGet, "/atom.xml", nil))
	if atomRec.Code != http.StatusOK {
		t.Fatalf("GET /atom.xml status = %d, body=%s", atomRec.Code, atomRec.Body.String())
	}
	if ct := atomRec.Header().Get("Content-Type"); ct != "application/atom+xml; charset=utf-8" {
		t.Fatalf("Atom Content-Type = %q", ct)
	}
	assertValidXML(t, atomRec.Body.String())
}

func TestFrontmatterSecurityAliasesMergeAndFailClosedBools(t *testing.T) {
	t.Parallel()

	// 1. Cyclic YAML alias must fail cleanly with ErrInvalidFrontmatter (no stack overflow).
	_, err := content.ParseDocument("cycle.md", "---\ntitle: Crash\npayload: &loop [*loop]\n---\nBody")
	if !errors.Is(err, content.ErrInvalidFrontmatter) {
		t.Fatalf("cyclic alias err=%v, want ErrInvalidFrontmatter", err)
	}

	// 2. Exponential YAML alias bomb must hit node budget with ErrInvalidFrontmatter.
	bomb := "---\ntitle: Bomb\n" +
		"a: &a [x,x,x,x,x,x,x,x,x,x]\n" +
		"b: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a,*a]\n" +
		"c: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b,*b]\n" +
		"d: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c,*c]\n" +
		"e: &e [*d,*d,*d,*d,*d,*d,*d,*d,*d,*d]\n" +
		"---\nBody"
	_, err = content.ParseDocument("bomb.md", bomb)
	if !errors.Is(err, content.ErrInvalidFrontmatter) {
		t.Fatalf("alias bomb err=%v, want ErrInvalidFrontmatter", err)
	}

	// 3. Numeric draft: 1 and published: 0 must mark document as draft (never fail open).
	doc1, err := content.ParseDocument("d1.md", "---\ntitle: D1\ndraft: 1\n---\nSecret")
	if err != nil || !doc1.Draft {
		t.Fatalf("draft: 1 expected Draft=true, got (%+v, %v)", doc1, err)
	}
	doc2, err := content.ParseDocument("d2.md", "---\ntitle: D2\npublished: 0\n---\nSecret")
	if err != nil || !doc2.Draft {
		t.Fatalf("published: 0 expected Draft=true, got (%+v, %v)", doc2, err)
	}

	// 4. YAML merge key (<<: *defaults) must apply merged draft: true.
	doc3, err := content.ParseDocument("d3.md", "---\ntitle: D3\ndefaults: &defaults\n  draft: true\n<<: *defaults\n---\nSecret")
	if err != nil || !doc3.Draft {
		t.Fatalf("YAML merge draft: true expected Draft=true, got (%+v, %v)", doc3, err)
	}

	// 5. Duplicate keys and invalid boolean strings must fail closed with ErrInvalidFrontmatter.
	if _, err := content.ParseDocument("dup.md", "---\ntitle: Dup\ndraft: true\ndraft: false\n---\nSecret"); !errors.Is(err, content.ErrInvalidFrontmatter) {
		t.Fatalf("duplicate key err=%v, want ErrInvalidFrontmatter", err)
	}
	if _, err := content.ParseDocument("badbool.md", "---\ntitle: Bad\ndraft: maybe\n---\nSecret"); !errors.Is(err, content.ErrInvalidFrontmatter) {
		t.Fatalf("invalid bool err=%v, want ErrInvalidFrontmatter", err)
	}
}

func TestExcerptUnicodeCaseFoldAndDeduplicateID(t *testing.T) {
	t.Parallel()

	// Expanding (Ⱥ 2->3 bytes) and shrinking (ẞ 3->2, İ 2->1) runes before <!-- more --> must not panic or corrupt UTF-8.
	for _, tc := range []struct {
		name string
		md   string
		want string
	}{
		{"expanding", "\u023A<!-- more -->After", "\u023A"},
		{"shrinking-sharp-s", "ẞ hello<!-- more -->After", "ẞ hello"},
		{"shrinking-turkish-i", "İstanbul<!-- more -->After", "İstanbul"},
	} {
		out, err := content.RenderMarkdown(tc.md, content.DefaultRenderOptions())
		if err != nil {
			t.Fatalf("%s: RenderMarkdown error: %v", tc.name, err)
		}
		if out.Excerpt != tc.want {
			t.Fatalf("%s: excerpt = %q, want %q", tc.name, out.Excerpt, tc.want)
		}
		if strings.Contains(out.HTML, "more") || strings.Contains(out.HTML, "\uFFFD") {
			t.Fatalf("%s: corrupted HTML: %q", tc.name, out.HTML)
		}
	}

	// Heading ID deduplication must never emit duplicate IDs in either order.
	res1, err := content.RenderMarkdown("## A\n\n## A\n\n## A-2\n", content.DefaultRenderOptions())
	if err != nil {
		t.Fatalf("RenderMarkdown headings1: %v", err)
	}
	if len(res1.TOC) != 3 || res1.TOC[0].ID != "a" || res1.TOC[1].ID != "a-2" || res1.TOC[2].ID != "a-2-2" {
		t.Fatalf("unexpected TOC1: %+v", res1.TOC)
	}
	res2, err := content.RenderMarkdown("## B\n\n## B-2\n\n## B\n", content.DefaultRenderOptions())
	if err != nil {
		t.Fatalf("RenderMarkdown headings2: %v", err)
	}
	if len(res2.TOC) != 3 || res2.TOC[0].ID != "b" || res2.TOC[1].ID != "b-2" || res2.TOC[2].ID != "b-3" {
		t.Fatalf("unexpected TOC2: %+v", res2.TOC)
	}
}

func TestLoadDirSymlinkCycleAndEscape(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.md"), []byte("---\ntitle: Hello\n---\nHi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(dir, "loop")); err != nil {
		t.Fatal(err)
	}
	col, err := content.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir with in-root symlink loop failed: %v", err)
	}
	if col.Len() != 1 {
		t.Fatalf("expected 1 document with symlink loop broken, got %d", col.Len())
	}

	// Escaping symlink must still be rejected with ErrPathEscape.
	secretFile := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(secretFile, []byte("---\ntitle: Secret\n---\nNo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretFile, filepath.Join(dir, "escape.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := content.LoadDir(dir); !errors.Is(err, content.ErrPathEscape) {
		t.Fatalf("escaping symlink err=%v, want ErrPathEscape", err)
	}
}

func TestBrowseUnknownFilterTimestampsURLEscapingAndFeedAuthors(t *testing.T) {
	t.Parallel()

	col, err := content.LoadEmbedded([]content.EmbeddedEntry{
		{SourcePath: "early.md", Content: "---\ntitle: Early UTC\nslug: early\ndate: 2026-01-01T01:00:00Z\ntags: [Go]\ncategory: dev\n---\nBody"},
		{SourcePath: "later.md", Content: "---\ntitle: Later Offset\nslug: later\ndate: 2026-01-01T00:30:00-02:00\ntags: [Go]\ncategory: dev\nauthor: Jane Doe\n---\nBody"},
		{SourcePath: "pct.md", Content: "---\ntitle: Percent\nslug: \"100%\"\ndate: 2025-12-31\nauthor: jane@example.com\n---\nBody"},
	})
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}

	// 1. Chronological ordering across timezone offsets: 00:30-02:00 (02:30Z) is NEWER than 01:00Z.
	pub := col.Published()
	if pub[0].Slug != "later" || pub[1].Slug != "early" {
		t.Fatalf("unexpected chronological order: %q, %q", pub[0].Slug, pub[1].Slug)
	}
	// PublishedAsOf(01:00Z) must NOT prematurely include 00:30-02:00 (02:30Z).
	asOf := col.PublishedAsOf("2026-01-01T01:00:00Z")
	if len(asOf) != 2 || asOf[0].Slug != "early" {
		t.Fatalf("PublishedAsOf leaked future offset post: %+v", asOf)
	}

	// 2. Unknown tag or category in Browse returns 0 items, not full collection.
	brTag := col.Browse(content.BrowseQuery{Tag: "does-not-exist"})
	if len(brTag.Items) != 0 || brTag.Total != 0 || len(brTag.Tags) == 0 {
		t.Fatalf("unknown tag should yield 0 items with facets preserved: %+v", brTag)
	}
	brCat := col.Browse(content.BrowseQuery{Category: "missing"})
	if len(brCat.Items) != 0 || brCat.Total != 0 {
		t.Fatalf("unknown category should yield 0 items: %+v", brCat)
	}

	// 3. Search deduplicates/caps repetitive terms cleanly.
	hits := col.Search(strings.Repeat("body ", 10000))
	if len(hits) != 3 {
		t.Fatalf("expected 3 hits for capped repetitive search, got %d", len(hits))
	}

	// 4. RSS uses <dc:creator> for display names, <author> for email, escapes % in slug URLs; Atom emits fallback feed author.
	feedCfg := content.DefaultFeedConfig("My Blog", "https://example.com", "/blog", "https://example.com/rss.xml", "Desc")
	rss, err := col.ToRSS(feedCfg)
	if err != nil {
		t.Fatalf("ToRSS: %v", err)
	}
	assertValidXML(t, rss)
	if !strings.Contains(rss, "<dc:creator>Jane Doe</dc:creator>") ||
		!strings.Contains(rss, "<author>jane@example.com</author>") ||
		!strings.Contains(rss, "https://example.com/blog/100%25") {
		t.Fatalf("unexpected RSS output:\n%s", rss)
	}
	atomCfg := content.DefaultFeedConfig("My Blog", "https://example.com", "/blog", "https://example.com/atom.xml", "Desc")
	atom, err := col.ToAtom(atomCfg)
	if err != nil {
		t.Fatalf("ToAtom: %v", err)
	}
	assertValidXML(t, atom)
	if !strings.Contains(atom, "<author>\n    <name>My Blog</name>\n  </author>") {
		t.Fatalf("Atom missing fallback feed author when entry omits author:\n%s", atom)
	}
}

func TestDateSortTransitivityAndStrictTimestampParsing(t *testing.T) {
	t.Parallel()

	// All 6 permutations of A (valid offset), B (valid UTC), C (invalid date) must yield identical order.
	base := []*content.Document{
		{Frontmatter: content.Frontmatter{Title: "A", Slug: "a", Date: "2026-03-01T00:15:00+02:00"}}, // 2026-02-28T22:15:00Z
		{Frontmatter: content.Frontmatter{Title: "B", Slug: "b", Date: "2026-02-28T23:00:00Z"}},      // 2026-02-28T23:00:00Z (newer than A)
		{Frontmatter: content.Frontmatter{Title: "C", Slug: "c", Date: "2026-02-29"}},                // invalid leap day
	}
	perms := [][3]int{
		{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0},
	}
	for _, p := range perms {
		col, err := content.FromDocuments([]*content.Document{base[p[0]], base[p[1]], base[p[2]]})
		if err != nil {
			t.Fatalf("FromDocuments(%v): %v", p, err)
		}
		got := col.Published()
		if len(got) != 3 || got[0].Slug != "b" || got[1].Slug != "a" || got[2].Slug != "c" {
			t.Fatalf("perm %v order = [%s, %s, %s], want [b, a, c]", p, got[0].Slug, got[1].Slug, got[2].Slug)
		}
	}

	// Offset without colon (+0200) parses accurately, while malformed suffixes are NOT silently truncated to midnight.
	col2, err := content.FromDocuments([]*content.Document{
		{Frontmatter: content.Frontmatter{Title: "OffsetNoColon", Slug: "no-colon", Date: "2026-04-10T18:30:00+0200"}},
		{Frontmatter: content.Frontmatter{Title: "BadSuffix", Slug: "bad-suffix", Date: "2026-04-10T99:99:99Z"}},
		{Frontmatter: content.Frontmatter{Title: "DateOnly", Slug: "date-only", Date: "2026-04-10"}},
	})
	if err != nil {
		t.Fatalf("FromDocuments timestamps: %v", err)
	}
	// 18:30+0200 is 16:30Z -> strictly after 2026-04-10T12:00:00Z, while date-only is 00:00Z.
	// Malformed bad-suffix must NOT leak into PublishedAsOf.
	asOfNoon := col2.PublishedAsOf("2026-04-10T12:00:00Z")
	if len(asOfNoon) != 1 || asOfNoon[0].Slug != "date-only" {
		t.Fatalf("PublishedAsOf noon got %+v, want only [date-only]", asOfNoon)
	}
	asOfEvening := col2.PublishedAsOf("2026-04-10T17:00:00Z")
	if len(asOfEvening) != 2 || asOfEvening[0].Slug != "no-colon" || asOfEvening[1].Slug != "date-only" {
		t.Fatalf("PublishedAsOf evening got %+v, want [no-colon, date-only]", asOfEvening)
	}
}

func TestCollectionImmutabilityValidationAndJSONRoundTripSearch(t *testing.T) {
	t.Parallel()

	// Nil document and invalid/duplicate normalized slugs rejected.
	if _, err := content.FromDocuments([]*content.Document{nil}); !errors.Is(err, content.ErrInvalidConfig) {
		t.Fatalf("nil doc err=%v, want ErrInvalidConfig", err)
	}
	if _, err := content.FromDocuments([]*content.Document{{Frontmatter: content.Frontmatter{Title: "Bad", Slug: ""}}}); !errors.Is(err, content.ErrInvalidSlug) {
		t.Fatalf("empty slug err=%v, want ErrInvalidSlug", err)
	}
	if _, err := content.FromDocuments([]*content.Document{
		{Frontmatter: content.Frontmatter{Title: "A", Slug: "/hello/"}},
		{Frontmatter: content.Frontmatter{Title: "B", Slug: "hello"}},
	}); !errors.Is(err, content.ErrDuplicateSlug) {
		t.Fatalf("duplicate normalized slug err=%v, want ErrDuplicateSlug", err)
	}

	// Non-canonical slug is normalized and retrievable; mutations to input or output do not corrupt Collection.
	inputDoc, err := content.ParseDocument("orig.md", "---\ntitle: Original\nslug: /original/\ntags: [Go]\nauthor:\n  name: Ada\n  meta:\n    role: dev\n---\nUniqueBodyKeyword here.\n")
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}
	inputDoc.Slug = "/original/"
	col, err := content.FromDocuments([]*content.Document{inputDoc})
	if err != nil {
		t.Fatalf("FromDocuments: %v", err)
	}

	// Mutate original input after construction.
	inputDoc.Slug = "mutated-input"
	inputDoc.Title = "Mutated"
	inputDoc.Tags[0] = "MutatedTag"
	inputDoc.Extra["author"].(map[string]any)["name"] = "Evil"

	got, ok := col.Get("original")
	if !ok || got.Slug != "original" || got.Title != "Original" || got.Tags[0] != "Go" || got.Extra["author"].(map[string]any)["name"] != "Ada" {
		t.Fatalf("input mutation leaked into collection: %+v", got)
	}

	// Mutate returned document and summary.
	summary := got.ToSummary()
	summary.Tags[0] = "SummaryMutated"
	summary.Extra["author"].(map[string]any)["name"] = "SummaryEvil"
	if got.Tags[0] != "Go" || got.Extra["author"].(map[string]any)["name"] != "Ada" {
		t.Fatalf("ToSummary mutation leaked into source document: %+v", got)
	}

	got.Slug = "renamed"
	got.Title = "Renamed"
	got.Tags[0] = "RenamedTag"
	got.Extra["author"].(map[string]any)["name"] = "Changed"

	gotAgain, ok := col.Get("original")
	if !ok || gotAgain.Slug != "original" || gotAgain.Title != "Original" || gotAgain.Tags[0] != "Go" || gotAgain.Extra["author"].(map[string]any)["name"] != "Ada" {
		t.Fatalf("output mutation corrupted collection: %+v", gotAgain)
	}

	// Concurrent reads + caller mutations under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				d, ok := col.Get("original")
				if !ok || d.Slug != "original" {
					t.Errorf("concurrent Get failed")
					return
				}
				d.Slug = "other"
				d.Tags[0] = "x"
				if len(col.Search("UniqueBodyKeyword")) != 1 {
					t.Errorf("concurrent Search failed")
					return
				}
			}
		}()
	}
	wg.Wait()

	// JSON round-trip preserves body search via Markdown plainText reconstruction.
	encoded, err := json.Marshal(gotAgain)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var restored content.Document
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	restoredCol, err := content.FromDocuments([]*content.Document{&restored})
	if err != nil {
		t.Fatalf("FromDocuments(restored): %v", err)
	}
	if hits := restoredCol.Search("UniqueBodyKeyword"); len(hits) != 1 || hits[0].Slug != "original" {
		t.Fatalf("body search failed after JSON round-trip: %+v", hits)
	}
}

func TestFacetSlugCollisionsAndPaginationDefaults(t *testing.T) {
	t.Parallel()

	col, err := content.FromDocuments([]*content.Document{
		{Frontmatter: content.Frontmatter{Title: "C Post", Slug: "c-post", Tags: []string{"C"}, Category: "C"}},
		{Frontmatter: content.Frontmatter{Title: "C# Post", Slug: "csharp-post", Tags: []string{"C#"}, Category: "C#"}},
		{Frontmatter: content.Frontmatter{Title: "C++ Post", Slug: "cpp-post", Tags: []string{"C++"}, Category: "C++"}},
		{Frontmatter: content.Frontmatter{Title: "Bang Post", Slug: "bang-post", Tags: []string{"!!!"}, Category: "!!!"}},
		{Frontmatter: content.Frontmatter{Title: "Q Post", Slug: "q-post", Tags: []string{"???"}, Category: "???"}},
	})
	if err != nil {
		t.Fatalf("FromDocuments: %v", err)
	}

	tags := col.Tags()
	slugByTag := map[string]string{}
	for _, tc := range tags {
		slugByTag[tc.Tag] = tc.Slug
	}
	if slugByTag["C"] == slugByTag["C#"] || slugByTag["C#"] == slugByTag["C++"] || slugByTag["C"] == slugByTag["C++"] {
		t.Fatalf("expected unique slugs for C/C#/C++, got %+v", tags)
	}

	for _, tc := range []struct {
		query    string
		wantSlug string
		wantName string
	}{
		{"C++", "cpp-post", "C++"},
		{slugByTag["C++"], "cpp-post", "C++"},
		{"C#", "csharp-post", "C#"},
		{slugByTag["C#"], "csharp-post", "C#"},
		{"C", "c-post", "C"},
		{"!!!", "bang-post", "!!!"},
		{"???", "q-post", "???"},
	} {
		byTag := col.ByTag(tc.query)
		if len(byTag) != 1 || byTag[0].Slug != tc.wantSlug {
			t.Fatalf("ByTag(%q) = %+v, want [%s]", tc.query, byTag, tc.wantSlug)
		}
		br := col.Browse(content.BrowseQuery{Tag: tc.query})
		if len(br.Items) != 1 || br.Items[0].Slug != tc.wantSlug || br.ActiveTag != tc.wantName {
			t.Fatalf("Browse(Tag=%q) = items:%+v active:%q, want [%s] / %q", tc.query, br.Items, br.ActiveTag, tc.wantSlug, tc.wantName)
		}
		byCat := col.ByCategory(tc.query)
		if len(byCat) != 1 || byCat[0].Slug != tc.wantSlug {
			t.Fatalf("ByCategory(%q) = %+v, want [%s]", tc.query, byCat, tc.wantSlug)
		}
	}

	// Pagination default consistency: Paginate(1, 0) matches Browse(BrowseQuery{}).
	docs := make([]*content.Document, 15)
	for i := range docs {
		docs[i] = &content.Document{
			Frontmatter: content.Frontmatter{
				Title: fmt.Sprintf("Doc %02d", i+1),
				Slug:  fmt.Sprintf("doc-%02d", i+1),
			},
		}
	}
	bigCol, err := content.FromDocuments(docs)
	if err != nil {
		t.Fatalf("FromDocuments(15): %v", err)
	}
	pg := bigCol.Paginate(1, 0)
	br := bigCol.Browse(content.BrowseQuery{})
	if pg.PerPage != content.DefaultPostsPerPage || pg.PerPage != br.PerPage || pg.PageCount != br.PageCount || len(pg.Items) != len(br.Items) {
		t.Fatalf("Paginate(1,0) = (perPage=%d, pages=%d, items=%d), Browse = (perPage=%d, pages=%d, items=%d)",
			pg.PerPage, pg.PageCount, len(pg.Items), br.PerPage, br.PageCount, len(br.Items))
	}
}

func TestMarkdownExcerptCodeIsolationTablesAndTruncation(t *testing.T) {
	t.Parallel()

	// 1. Excerpt markers inside inline code, fenced code, and indented code must stay literal.
	mdCode := "Intro paragraph here.\n\nInline `<!-- more -->` stays.\n\n```html\n<!-- more -->\n```\n\n    <!-- excerpt -->\n\nEnding."
	out, err := content.RenderMarkdown(mdCode, content.DefaultRenderOptions())
	if err != nil {
		t.Fatalf("RenderMarkdown(code): %v", err)
	}
	if !strings.Contains(out.HTML, "&lt;!-- more --&gt;") || !strings.Contains(out.HTML, "&lt;!-- excerpt --&gt;") {
		t.Fatalf("literal code markers were corrupted in HTML:\n%s", out.HTML)
	}
	if out.Excerpt != "Intro paragraph here." {
		t.Fatalf("unexpected excerpt when markers are only in code: %q", out.Excerpt)
	}

	// 2. Explicit excerpt preserves heading separation and autolink text.
	mdExplicit := "# Heading\n\nRead <https://example.com> today.\n\n<!-- more -->\n\nBody after marker."
	out2, err := content.RenderMarkdown(mdExplicit, content.DefaultRenderOptions())
	if err != nil {
		t.Fatalf("RenderMarkdown(explicit): %v", err)
	}
	if out2.Excerpt != "Heading Read https://example.com today." {
		t.Fatalf("explicit excerpt = %q, want %q", out2.Excerpt, "Heading Read https://example.com today.")
	}

	// 3. GFM table cells are space-separated in PlainText and counted accurately.
	mdTable := "| Col1 | Col2 |\n| --- | --- |\n| Go | Laravel |\n| Fast | Safe |\n"
	out3, err := content.RenderMarkdown(mdTable, content.DefaultRenderOptions())
	if err != nil {
		t.Fatalf("RenderMarkdown(table): %v", err)
	}
	if strings.Contains(out3.PlainText, "GoLaravel") || out3.WordCount != 6 {
		t.Fatalf("table plainText=%q wordCount=%d, want 6 separate words", out3.PlainText, out3.WordCount)
	}

	// 4. Excerpt truncation never exceeds ExcerptMaxChars (ASCII and Unicode).
	for _, s := range []string{
		strings.Repeat("a", 100),
		strings.Repeat("é", 100),
	} {
		opts := content.DefaultRenderOptions()
		opts.ExcerptMaxChars = 32
		res, err := content.RenderMarkdown(s, opts)
		if err != nil {
			t.Fatalf("RenderMarkdown(trunc): %v", err)
		}
		if n := utf8.RuneCountInString(res.Excerpt); n > 32 {
			t.Fatalf("excerpt rune count = %d (> 32): %q", n, res.Excerpt)
		}
	}
}

func TestSiteURLValidationSitemapLastModAndAtomUndatedStability(t *testing.T) {
	t.Parallel()

	col, err := content.FromDocuments([]*content.Document{
		{Frontmatter: content.Frontmatter{Title: "DateOnly", Slug: "d1", Date: "2026-04-10"}},
		{Frontmatter: content.Frontmatter{Title: "SpaceTS", Slug: "d2", Date: "2026-04-10 15:30:00"}},
		{Frontmatter: content.Frontmatter{Title: "OffsetTS", Slug: "d3", Date: "2026-04-10T18:30:00+02:00"}},
		{Frontmatter: content.Frontmatter{Title: "BadDate", Slug: "d4", Date: "not-a-date"}},
		{Frontmatter: content.Frontmatter{Title: "Undated", Slug: "d5"}},
	})
	if err != nil {
		t.Fatalf("FromDocuments: %v", err)
	}

	// SiteURL with query or fragment must be rejected; FeedURL may keep a query string.
	for _, bad := range []string{
		"https://example.com?lang=en",
		"https://example.com?",
		"https://example.com#frag",
	} {
		if _, err := col.SitemapEntries(bad, "/blog"); !errors.Is(err, content.ErrInvalidConfig) {
			t.Fatalf("SitemapEntries(%q) err=%v, want ErrInvalidConfig", bad, err)
		}
		cfg := content.DefaultFeedConfig("Blog", bad, "/blog", "https://example.com/rss.xml", "Desc")
		if _, err := col.ToRSS(cfg); !errors.Is(err, content.ErrInvalidConfig) {
			t.Fatalf("ToRSS(siteURL=%q) err=%v, want ErrInvalidConfig", bad, err)
		}
	}

	// Valid SiteURL with path prefix and FeedURL with query string succeeds.
	okCfg := content.DefaultFeedConfig("Blog", "https://example.com/site/", "/blog", "https://example.com/rss.xml?format=rss", "Desc")
	rss, err := col.ToRSS(okCfg)
	if err != nil {
		t.Fatalf("ToRSS with path prefix + feed query failed: %v", err)
	}
	if !strings.Contains(rss, "https://example.com/site/blog/d1") || !strings.Contains(rss, "https://example.com/rss.xml?format=rss") {
		t.Fatalf("unexpected RSS URLs:\n%s", rss)
	}

	// Sitemap lastmod normalization.
	entries, err := col.SitemapEntries("https://example.com", "/blog")
	if err != nil {
		t.Fatalf("SitemapEntries: %v", err)
	}
	lastModBySlug := map[string]string{}
	for _, e := range entries {
		parts := strings.Split(e.Loc, "/")
		lastModBySlug[parts[len(parts)-1]] = e.LastMod
	}
	if lastModBySlug["d1"] != "2026-04-10" ||
		lastModBySlug["d2"] != "2026-04-10T15:30:00Z" ||
		lastModBySlug["d3"] != "2026-04-10T16:30:00Z" ||
		lastModBySlug["d4"] != "" ||
		lastModBySlug["d5"] != "" {
		t.Fatalf("unexpected sitemap lastmods: %+v", lastModBySlug)
	}

	// Atom undated entries retain stable <updated> when a newer dated article is added.
	atomCfg := content.DefaultFeedConfig("Blog", "https://example.com", "/blog", "https://example.com/atom.xml", "Desc")
	docUndated := &content.Document{Frontmatter: content.Frontmatter{Title: "Evergreen", Slug: "evergreen"}}
	docOld := &content.Document{Frontmatter: content.Frontmatter{Title: "Old", Slug: "old", Date: "2026-01-01"}}
	docNew := &content.Document{Frontmatter: content.Frontmatter{Title: "New", Slug: "new", Date: "2026-06-01"}}

	atom1, err := content.RenderAtom([]*content.Document{docOld, docUndated}, atomCfg)
	if err != nil {
		t.Fatalf("RenderAtom 1: %v", err)
	}
	atom2, err := content.RenderAtom([]*content.Document{docNew, docOld, docUndated}, atomCfg)
	if err != nil {
		t.Fatalf("RenderAtom 2: %v", err)
	}
	extractEntryUpdated := func(feedXML, slug string) string {
		marker := "<id>https://example.com/blog/" + slug + "</id>"
		idx := strings.Index(feedXML, marker)
		if idx < 0 {
			t.Fatalf("missing entry %s", slug)
		}
		rest := feedXML[idx:]
		start := strings.Index(rest, "<updated>")
		end := strings.Index(rest, "</updated>")
		return rest[start+len("<updated>") : end]
	}
	u1 := extractEntryUpdated(atom1, "evergreen")
	u2 := extractEntryUpdated(atom2, "evergreen")
	if u1 != u2 || u1 == "2026-01-01T00:00:00Z" || u2 == "2026-06-01T00:00:00Z" {
		t.Fatalf("undated Atom entry <updated> shifted: before=%q after=%q", u1, u2)
	}
}
