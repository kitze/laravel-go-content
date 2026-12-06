package content_test

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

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
