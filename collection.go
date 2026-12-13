package content

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"go.laravel.com/head"
)

// Document is a fully parsed and compiled Markdown content document.
type Document struct {
	Frontmatter
	SourcePath         string    `json:"sourcePath"`
	Markdown           string    `json:"markdown"`
	HTML               string    `json:"html"`
	TOC                []Heading `json:"toc"`
	Excerpt            string    `json:"excerpt"`
	WordCount          int       `json:"wordCount"`
	ReadingTimeMinutes int       `json:"readingTimeMinutes"`
	plainText          string
}

// Summary is a lightweight metadata projection of Document without full Markdown/HTML bodies.
type Summary struct {
	Frontmatter
	Excerpt            string `json:"excerpt"`
	WordCount          int    `json:"wordCount"`
	ReadingTimeMinutes int    `json:"readingTimeMinutes"`
}

// EmbeddedEntry pairs a relative source name (e.g. "posts/hello.md") with raw Markdown bytes.
type EmbeddedEntry struct {
	SourcePath string
	Content    string
}

// ParseDocument parses a single Markdown file with optional YAML frontmatter.
func ParseDocument(sourceName, raw string, opts ...RenderOptions) (*Document, error) {
	opt := DefaultRenderOptions()
	if len(opts) > 0 {
		opt = opts[0].normalized()
	}

	split, err := SplitFrontmatter(sourceName, raw)
	if err != nil {
		return nil, err
	}

	rendered, err := RenderMarkdown(split.Body, opt)
	if err != nil {
		return nil, err
	}

	var fm Frontmatter
	if split.HasFrontmatter {
		reqTitle := opt.RequireFrontmatterTitle && rendered.FirstH1 == ""
		fm, err = ParseFrontmatter(sourceName, split.FrontmatterYAML, "", reqTitle)
		if err != nil {
			return nil, err
		}
	} else {
		slug, sErr := ValidateSlug(sourceName, DeriveSlugFromSource(sourceName))
		if sErr != nil {
			return nil, sErr
		}
		fm = Frontmatter{
			Slug:  slug,
			Tags:  []string{},
			Extra: map[string]any{},
		}
	}

	if fm.Title == "" {
		switch {
		case rendered.FirstH1 != "":
			fm.Title = rendered.FirstH1
		case opt.RequireFrontmatterTitle:
			return nil, &Error{
				Kind:    ErrKindMissingField,
				Message: fmt.Sprintf("missing or empty required field 'title' in %q", sourceName),
			}
		default:
			fm.Title = humanizeSlug(fm.Slug)
		}
	}

	excerpt := rendered.Excerpt
	if excerpt == "" {
		excerpt = fm.Description
	}

	return &Document{
		Frontmatter:        fm,
		SourcePath:         sourceName,
		Markdown:           split.Body,
		HTML:               rendered.HTML,
		TOC:                rendered.TOC,
		Excerpt:            excerpt,
		WordCount:          rendered.WordCount,
		ReadingTimeMinutes: rendered.ReadingTimeMinutes,
		plainText:          rendered.PlainText,
	}, nil
}

// IsPublished reports whether the document is not marked as a draft.
func (d *Document) IsPublished() bool { return !d.Draft }

// SummaryText returns Frontmatter.Description when set, otherwise falls back to Excerpt.
func (d *Document) SummaryText() string {
	if strings.TrimSpace(d.Description) != "" {
		return d.Description
	}
	return d.Excerpt
}

// LastModified returns Updated when set, otherwise Date.
func (d *Document) LastModified() string {
	if strings.TrimSpace(d.Updated) != "" {
		return d.Updated
	}
	return d.Date
}

// ToSummary builds a lightweight Summary without Markdown or HTML.
func (d *Document) ToSummary() Summary {
	return Summary{
		Frontmatter:        cloneFrontmatter(d.Frontmatter),
		Excerpt:            d.Excerpt,
		WordCount:          d.WordCount,
		ReadingTimeMinutes: d.ReadingTimeMinutes,
	}
}

func cloneValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		if val == nil {
			return nil
		}
		out := make(map[string]any, len(val))
		for k, elem := range val {
			out[k] = cloneValue(elem)
		}
		return out
	case []any:
		if val == nil {
			return nil
		}
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = cloneValue(elem)
		}
		return out
	case []string:
		return slices.Clone(val)
	default:
		return v
	}
}

func cloneFrontmatter(fm Frontmatter) Frontmatter {
	fm.Tags = slices.Clone(fm.Tags)
	if fm.Extra != nil {
		fm.Extra = cloneValue(fm.Extra).(map[string]any)
	}
	return fm
}

func cloneDocument(doc *Document) *Document {
	if doc == nil {
		return nil
	}
	cp := *doc
	cp.Frontmatter = cloneFrontmatter(doc.Frontmatter)
	cp.TOC = slices.Clone(doc.TOC)
	return &cp
}

func cloneDocuments(docs []*Document) []*Document {
	if docs == nil {
		return nil
	}
	out := make([]*Document, len(docs))
	for i, doc := range docs {
		out[i] = cloneDocument(doc)
	}
	return out
}

// Head builds SEO and OpenGraph go.laravel.com/head.Head metadata for this document.
func (d *Document) Head(canonicalURL string) head.Head {
	h := head.Head{
		Title:       d.Title,
		Description: d.SummaryText(),
		Type:        "article",
		Meta:        map[string]string{},
	}
	if strings.TrimSpace(canonicalURL) != "" {
		h.Canonical = head.CanonicalURL(canonicalURL)
	}
	if d.Cover != "" {
		h.Images = []head.Image{{URL: d.Cover, Alt: d.Title}}
	}
	if d.Date != "" {
		h.Meta["article:published_time"] = d.Date
	}
	if d.Updated != "" {
		h.Meta["article:modified_time"] = d.Updated
	}
	if d.Author != "" {
		h.Meta["article:author"] = d.Author
	}
	if d.Category != "" {
		h.Meta["article:section"] = d.Category
	}
	return h
}

// TagCount aggregates how many documents carry a tag.
type TagCount struct {
	Tag   string `json:"tag"`
	Slug  string `json:"slug"`
	Count int    `json:"count"`
}

// CategoryCount aggregates how many documents belong to a category.
type CategoryCount struct {
	Category string `json:"category"`
	Slug     string `json:"slug"`
	Count    int    `json:"count"`
}

// AdjacentDocuments holds the previous (older) and next (newer) published documents around a slug.
type AdjacentDocuments struct {
	Previous *Document `json:"previous,omitempty"`
	Next     *Document `json:"next,omitempty"`
}

// Page holds one paginated slice of content items.
type Page[T any] struct {
	Items     []T  `json:"items"`
	Page      int  `json:"page"`
	PerPage   int  `json:"perPage"`
	PageCount int  `json:"pageCount"`
	Total     int  `json:"total"`
	HasPrev   bool `json:"hasPrev"`
	HasNext   bool `json:"hasNext"`
}

// BrowseQuery filters, searches, and paginates a Collection.
type BrowseQuery struct {
	Page          int    `json:"page,omitempty"`
	PerPage       int    `json:"perPage,omitempty"`
	Tag           string `json:"tag,omitempty"`
	Category      string `json:"category,omitempty"`
	Search        string `json:"search,omitempty"`
	IncludeDrafts bool   `json:"includeDrafts,omitempty"`
}

// BrowseResult holds filtered & paginated items together with tag and category facets.
type BrowseResult[T any] struct {
	Items          []T             `json:"items"`
	Page           int             `json:"page"`
	PerPage        int             `json:"perPage"`
	PageCount      int             `json:"pageCount"`
	Total          int             `json:"total"`
	ActiveTag      string          `json:"activeTag,omitempty"`
	ActiveCategory string          `json:"activeCategory,omitempty"`
	Search         string          `json:"search,omitempty"`
	Tags           []TagCount      `json:"tags"`
	Categories     []CategoryCount `json:"categories"`
}

// SitemapEntry is a sitemap record ready for sitemap generators.
type SitemapEntry struct {
	Loc        string  `json:"loc"`
	LastMod    string  `json:"lastmod,omitempty"`
	ChangeFreq string  `json:"changefreq,omitempty"`
	Priority   float32 `json:"priority,omitempty"`
	Image      string  `json:"image,omitempty"`
}

type docSearchIndex struct {
	title string
	desc  string
	cat   string
	body  string
	tags  []string
}

// Collection is an immutable, zero-latency indexed set of compiled Markdown documents.
// It is safe for concurrent read access from HTTP handlers.
type Collection struct {
	documents []*Document
	bySlug    map[string]int
	searchIdx map[*Document]docSearchIndex
}

// Empty returns an empty Collection.
func Empty() *Collection {
	return &Collection{
		bySlug:    make(map[string]int),
		searchIdx: make(map[*Document]docSearchIndex),
	}
}

// LoadFS recursively loads all .md, .mdx, and .markdown files from an embedded or OS fs.FS.
// Dotfiles and hidden directories (prefixed with ".") are skipped automatically.
func LoadFS(fsys fs.FS, opts ...RenderOptions) (*Collection, error) {
	if fsys == nil {
		return Empty(), nil
	}
	var paths []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." {
			return nil
		}
		base := path.Base(p)
		if strings.HasPrefix(base, ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() && isMarkdownExt(p) {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)

	docs := make([]*Document, 0, len(paths))
	for _, p := range paths {
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, err
		}
		doc, err := ParseDocument(p, string(raw), opts...)
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return FromDocuments(docs)
}

// LoadEmbedded parses an explicit slice of EmbeddedEntry records into a Collection.
func LoadEmbedded(entries []EmbeddedEntry, opts ...RenderOptions) (*Collection, error) {
	docs := make([]*Document, 0, len(entries))
	for _, e := range entries {
		doc, err := ParseDocument(e.SourcePath, e.Content, opts...)
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return FromDocuments(docs)
}

// LoadDir recursively loads Markdown files from a filesystem directory,
// skipping hidden files/directories, breaking symlink cycles, and rejecting symlinks that escape dir.
func LoadDir(dir string, opts ...RenderOptions) (*Collection, error) {
	rootAbs, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	rootAbs, err = filepath.Abs(rootAbs)
	if err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(rootAbs)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	var files []string
	visitedDirs := make(map[string]bool)
	seenFiles := make(map[string]bool)
	var walk func(curr string) error
	walk = func(curr string) error {
		if visitedDirs[curr] {
			return nil
		}
		visitedDirs[curr] = true

		entries, err := os.ReadDir(curr)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			full := filepath.Join(curr, entry.Name())
			resolved, err := filepath.EvalSymlinks(full)
			if err != nil {
				return err
			}
			resolved, err = filepath.Abs(resolved)
			if err != nil {
				return err
			}
			relCheck, err := filepath.Rel(rootAbs, resolved)
			if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
				return &Error{
					Kind:    ErrKindPathEscape,
					Message: fmt.Sprintf("refused to load path escaping content root: %q", full),
				}
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return err
			}
			if info.IsDir() {
				if err := walk(resolved); err != nil {
					return err
				}
			} else if isMarkdownExt(resolved) && !seenFiles[resolved] {
				seenFiles[resolved] = true
				files = append(files, resolved)
			}
		}
		return nil
	}
	if err := walk(rootAbs); err != nil {
		return nil, err
	}
	sort.Strings(files)

	docs := make([]*Document, 0, len(files))
	for _, full := range files {
		rel, err := filepath.Rel(rootAbs, full)
		if err != nil {
			return nil, err
		}
		sourceName := filepath.ToSlash(rel)
		raw, err := root.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		doc, err := ParseDocument(sourceName, string(raw), opts...)
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return FromDocuments(docs)
}

// FromDocuments indexes and sorts pre-parsed documents newest-first (date DESC, undated last, slug ASC)
// and rejects nil documents, invalid slugs, and duplicate slugs.
func FromDocuments(docs []*Document) (*Collection, error) {
	type sortEntry struct {
		doc       *Document
		dateClass int // 0 = valid timestamp, 1 = non-empty invalid date, 2 = undated
		ts        time.Time
		rawDate   string
	}

	entries := make([]sortEntry, len(docs))
	for i, doc := range docs {
		if doc == nil {
			return nil, &Error{
				Kind:    ErrKindInvalidConfig,
				Message: fmt.Sprintf("nil document at index %d", i),
			}
		}
		slug, err := ValidateSlug(doc.SourcePath, doc.Slug)
		if err != nil {
			return nil, err
		}
		cloned := cloneDocument(doc)
		cloned.Slug = slug
		if cloned.plainText == "" && strings.TrimSpace(cloned.Markdown) != "" {
			rendered, err := RenderMarkdown(cloned.Markdown, DefaultRenderOptions())
			if err != nil {
				return nil, err
			}
			cloned.plainText = rendered.PlainText
		}

		rawDate := strings.TrimSpace(cloned.Date)
		entry := sortEntry{doc: cloned, rawDate: rawDate}
		switch {
		case rawDate == "":
			entry.dateClass = 2
		default:
			if ts, ok := parseContentTimestamp(rawDate); ok {
				entry.dateClass = 0
				entry.ts = ts
			} else {
				entry.dateClass = 1
			}
		}
		entries[i] = entry
	}

	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.dateClass != b.dateClass {
			return a.dateClass < b.dateClass
		}
		switch a.dateClass {
		case 0:
			if !a.ts.Equal(b.ts) {
				return a.ts.After(b.ts)
			}
		case 1:
			if a.rawDate != b.rawDate {
				return a.rawDate > b.rawDate
			}
		}
		return a.doc.Slug < b.doc.Slug
	})

	sorted := make([]*Document, len(entries))
	bySlug := make(map[string]int, len(entries))
	searchIdx := make(map[*Document]docSearchIndex, len(entries))
	for i, entry := range entries {
		doc := entry.doc
		if _, exists := bySlug[doc.Slug]; exists {
			return nil, &Error{
				Kind:    ErrKindDuplicateSlug,
				Message: fmt.Sprintf("duplicate content slug %q", doc.Slug),
			}
		}
		sorted[i] = doc
		bySlug[doc.Slug] = i
		searchIdx[doc] = buildSearchIndex(doc)
	}
	return &Collection{documents: sorted, bySlug: bySlug, searchIdx: searchIdx}, nil
}

// Len returns total documents including drafts.
func (c *Collection) Len() int { return len(c.documents) }

// IsEmpty reports whether the collection contains zero documents.
func (c *Collection) IsEmpty() bool { return len(c.documents) == 0 }

func (c *Collection) publishedInternal() []*Document {
	out := make([]*Document, 0, len(c.documents))
	for _, doc := range c.documents {
		if doc.IsPublished() {
			out = append(out, doc)
		}
	}
	return out
}

func (c *Collection) visibleInternal(includeDrafts bool) []*Document {
	if includeDrafts {
		return c.documents
	}
	return c.publishedInternal()
}

func (c *Collection) getInternal(slug string) (*Document, bool) {
	key := strings.Trim(strings.TrimSpace(slug), "/")
	idx, ok := c.bySlug[key]
	if !ok {
		return nil, false
	}
	return c.documents[idx], true
}

// All returns all documents (including drafts) sorted newest-first.
func (c *Collection) All() []*Document {
	return cloneDocuments(c.documents)
}

// Published returns published (!Draft) documents sorted newest-first.
func (c *Collection) Published() []*Document {
	return cloneDocuments(c.publishedInternal())
}

// Visible returns All() when includeDrafts is true, or Published() when false.
func (c *Collection) Visible(includeDrafts bool) []*Document {
	if includeDrafts {
		return c.All()
	}
	return c.Published()
}

// PublishedAsOf returns published documents whose Date (if set) is <= asOfISO.
func (c *Collection) PublishedAsOf(asOfISO string) []*Document {
	asOfTS, hasAsOfTS := parseContentTimestamp(asOfISO)
	out := make([]*Document, 0, len(c.documents))
	for _, doc := range c.documents {
		if !doc.IsPublished() {
			continue
		}
		if strings.TrimSpace(doc.Date) == "" {
			out = append(out, cloneDocument(doc))
			continue
		}
		if hasAsOfTS {
			if docTS, ok := parseContentTimestamp(doc.Date); ok && !docTS.After(asOfTS) {
				out = append(out, cloneDocument(doc))
			}
			continue
		}
		if doc.Date <= asOfISO {
			out = append(out, cloneDocument(doc))
		}
	}
	return out
}

// Drafts returns draft documents sorted newest-first.
func (c *Collection) Drafts() []*Document {
	var out []*Document
	for _, doc := range c.documents {
		if doc.Draft {
			out = append(out, cloneDocument(doc))
		}
	}
	return out
}

// Get looks up any document (including drafts) by canonical slug.
func (c *Collection) Get(slug string) (*Document, bool) {
	doc, ok := c.getInternal(slug)
	if !ok {
		return nil, false
	}
	return cloneDocument(doc), true
}

// GetPublished looks up a published document by canonical slug (returns false for drafts).
func (c *Collection) GetPublished(slug string) (*Document, bool) {
	doc, ok := c.getInternal(slug)
	if !ok || !doc.IsPublished() {
		return nil, false
	}
	return cloneDocument(doc), true
}

// ByTag returns published documents matching tag (case-insensitive display name or deterministic tag slug).
func (c *Collection) ByTag(tag string) []*Document {
	published := c.publishedInternal()
	activeTag := resolveTagFacet(tagsForDocs(published), tag)
	if activeTag == "" {
		return nil
	}
	var out []*Document
	for _, doc := range published {
		for _, t := range doc.Tags {
			if strings.EqualFold(t, activeTag) {
				out = append(out, cloneDocument(doc))
				break
			}
		}
	}
	return out
}

// ByCategory returns published documents matching category (case-insensitive display name or deterministic category slug).
func (c *Collection) ByCategory(category string) []*Document {
	published := c.publishedInternal()
	activeCat := resolveCategoryFacet(categoriesForDocs(published), category)
	if activeCat == "" {
		return nil
	}
	var out []*Document
	for _, doc := range published {
		if doc.Category != "" && strings.EqualFold(doc.Category, activeCat) {
			out = append(out, cloneDocument(doc))
		}
	}
	return out
}

// Tags returns all tags across published documents with post counts sorted alphabetically.
func (c *Collection) Tags() []TagCount {
	return tagsForDocs(c.publishedInternal())
}

// Categories returns all categories across published documents with post counts sorted alphabetically.
func (c *Collection) Categories() []CategoryCount {
	return categoriesForDocs(c.publishedInternal())
}

// Search performs case-insensitive multi-term AND search across published documents,
// ranked by weighted matches across title (10), tags (6), category (4), description (3), and body (1).
func (c *Collection) Search(query string) []*Document {
	return c.SearchWithDrafts(query, false)
}

// SearchWithDrafts runs weighted multi-term search optionally including drafts.
func (c *Collection) SearchWithDrafts(query string, includeDrafts bool) []*Document {
	terms := tokenizeQuery(query)
	base := c.visibleInternal(includeDrafts)
	if len(terms) == 0 {
		return cloneDocuments(base)
	}

	type scoredDoc struct {
		score int
		idx   int
		doc   *Document
	}
	var scored []scoredDoc
	for idx, doc := range base {
		if sc := c.scoreDoc(doc, terms); sc > 0 {
			scored = append(scored, scoredDoc{score: sc, idx: idx, doc: doc})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].idx < scored[j].idx
	})

	out := make([]*Document, len(scored))
	for i, s := range scored {
		out[i] = cloneDocument(s.doc)
	}
	return out
}

// Paginate paginates published documents (1-indexed page clamped to 1..=PageCount).
func (c *Collection) Paginate(page, perPage int) Page[*Document] {
	pg := paginateSlice(c.publishedInternal(), page, perPage)
	pg.Items = cloneDocuments(pg.Items)
	return pg
}

// Browse combines tag/category filtering, weighted full-text search, facets, and pagination.
func (c *Collection) Browse(query BrowseQuery) BrowseResult[*Document] {
	base := c.visibleInternal(query.IncludeDrafts)
	tags := tagsForDocs(base)
	categories := categoriesForDocs(base)

	tagNeedle := strings.TrimSpace(query.Tag)
	activeTag := resolveTagFacet(tags, tagNeedle)

	catNeedle := strings.TrimSpace(query.Category)
	activeCat := resolveCategoryFacet(categories, catNeedle)

	searchTrimmed := strings.TrimSpace(query.Search)
	terms := tokenizeQuery(searchTrimmed)

	type scoredDoc struct {
		score int
		idx   int
		doc   *Document
	}
	var filtered []scoredDoc
	if (tagNeedle != "" && activeTag == "") || (catNeedle != "" && activeCat == "") {
		// Requested tag or category does not exist in this collection: return zero items.
	} else {
		for idx, doc := range base {
			if activeTag != "" {
				matched := false
				for _, t := range doc.Tags {
					if strings.EqualFold(t, activeTag) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			if activeCat != "" && !strings.EqualFold(doc.Category, activeCat) {
				continue
			}
			if len(terms) == 0 {
				filtered = append(filtered, scoredDoc{idx: idx, doc: doc})
			} else if sc := c.scoreDoc(doc, terms); sc > 0 {
				filtered = append(filtered, scoredDoc{score: sc, idx: idx, doc: doc})
			}
		}
	}
	if len(terms) > 0 {
		sort.Slice(filtered, func(i, j int) bool {
			if filtered[i].score != filtered[j].score {
				return filtered[i].score > filtered[j].score
			}
			return filtered[i].idx < filtered[j].idx
		})
	}

	docs := make([]*Document, len(filtered))
	for i, s := range filtered {
		docs[i] = s.doc
	}
	perPage := query.PerPage
	if perPage <= 0 {
		perPage = DefaultPostsPerPage
	}
	pageNum := query.Page
	if pageNum <= 0 {
		pageNum = 1
	}
	pg := paginateSlice(docs, pageNum, perPage)

	return BrowseResult[*Document]{
		Items:          cloneDocuments(pg.Items),
		Page:           pg.Page,
		PerPage:        pg.PerPage,
		PageCount:      pg.PageCount,
		Total:          pg.Total,
		ActiveTag:      activeTag,
		ActiveCategory: activeCat,
		Search:         searchTrimmed,
		Tags:           tags,
		Categories:     categories,
	}
}

// Adjacent returns the previous (older) and next (newer) published documents around slug.
func (c *Collection) Adjacent(slug string) AdjacentDocuments {
	published := c.publishedInternal()
	key := strings.Trim(strings.TrimSpace(slug), "/")
	for pos, doc := range published {
		if doc.Slug == key {
			var adj AdjacentDocuments
			if pos > 0 {
				adj.Next = cloneDocument(published[pos-1])
			}
			if pos+1 < len(published) {
				adj.Previous = cloneDocument(published[pos+1])
			}
			return adj
		}
	}
	return AdjacentDocuments{}
}

// Related returns up to limit published documents related to slug by overlapping tags and category.
func (c *Collection) Related(slug string, limit int) []*Document {
	if limit <= 0 {
		return nil
	}
	target, ok := c.getInternal(slug)
	if !ok {
		return nil
	}
	targetTags := make(map[string]struct{}, len(target.Tags))
	for _, t := range target.Tags {
		targetTags[strings.ToLower(t)] = struct{}{}
	}
	targetCat := strings.ToLower(target.Category)

	type relDoc struct {
		overlap int
		idx     int
		doc     *Document
	}
	var scored []relDoc
	for idx, doc := range c.documents {
		if !doc.IsPublished() || doc.Slug == target.Slug {
			continue
		}
		overlap := 0
		for _, t := range doc.Tags {
			if _, ok := targetTags[strings.ToLower(t)]; ok {
				overlap += 2
			}
		}
		if targetCat != "" && strings.ToLower(doc.Category) == targetCat {
			overlap++
		}
		if overlap > 0 {
			scored = append(scored, relDoc{overlap: overlap, idx: idx, doc: doc})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].overlap != scored[j].overlap {
			return scored[i].overlap > scored[j].overlap
		}
		return scored[i].idx < scored[j].idx
	})
	if len(scored) > limit {
		scored = scored[:limit]
	}
	out := make([]*Document, len(scored))
	for i, s := range scored {
		out[i] = cloneDocument(s.doc)
	}
	return out
}

// SitemapEntries builds canonical sitemap entries for all published documents.
func (c *Collection) SitemapEntries(siteURL, basePath string) ([]SitemapEntry, error) {
	base, err := validateSiteURL(siteURL)
	if err != nil {
		return nil, err
	}
	prefix := normalizeBasePath(basePath)
	published := c.publishedInternal()
	out := make([]SitemapEntry, 0, len(published))
	for _, doc := range published {
		var img string
		if doc.Cover != "" {
			if strings.HasPrefix(doc.Cover, "http://") || strings.HasPrefix(doc.Cover, "https://") {
				img = doc.Cover
			} else {
				img = strings.TrimRight(base, "/") + "/" + strings.TrimLeft(doc.Cover, "/")
			}
		}
		lastMod := ""
		if rawMod := strings.TrimSpace(doc.LastModified()); rawMod != "" {
			if ts, ok := parseContentTimestamp(rawMod); ok {
				if len(rawMod) == len("2006-01-02") {
					lastMod = ts.Format("2006-01-02")
				} else {
					lastMod = ts.UTC().Format(time.RFC3339)
				}
			}
		}
		out = append(out, SitemapEntry{
			Loc:        joinURL(base, prefix, doc.Slug),
			LastMod:    lastMod,
			ChangeFreq: "weekly",
			Priority:   0.7,
			Image:      img,
		})
	}
	return out, nil
}

func isMarkdownExt(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return ext == ".md" || ext == ".mdx" || ext == ".markdown"
}

func tagsForDocs(docs []*Document) []TagCount {
	type entry struct {
		display string
		count   int
	}
	counts := make(map[string]*entry)
	for _, doc := range docs {
		for _, tag := range doc.Tags {
			key := strings.ToLower(tag)
			if e, ok := counts[key]; ok {
				e.count++
			} else {
				counts[key] = &entry{display: tag, count: 1}
			}
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	usedSlugs := make(map[string]int, len(keys))
	out := make([]TagCount, 0, len(keys))
	for _, k := range keys {
		e := counts[k]
		slug := ""
		if base := Slugify(e.display); base != "" {
			slug = deduplicateID(base, usedSlugs)
		}
		out = append(out, TagCount{Tag: e.display, Slug: slug, Count: e.count})
	}
	return out
}

func categoriesForDocs(docs []*Document) []CategoryCount {
	type entry struct {
		display string
		count   int
	}
	counts := make(map[string]*entry)
	for _, doc := range docs {
		if doc.Category == "" {
			continue
		}
		key := strings.ToLower(doc.Category)
		if e, ok := counts[key]; ok {
			e.count++
		} else {
			counts[key] = &entry{display: doc.Category, count: 1}
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	usedSlugs := make(map[string]int, len(keys))
	out := make([]CategoryCount, 0, len(keys))
	for _, k := range keys {
		e := counts[k]
		slug := ""
		if base := Slugify(e.display); base != "" {
			slug = deduplicateID(base, usedSlugs)
		}
		out = append(out, CategoryCount{Category: e.display, Slug: slug, Count: e.count})
	}
	return out
}

func resolveTagFacet(tags []TagCount, raw string) string {
	needle := strings.TrimSpace(raw)
	if needle == "" {
		return ""
	}
	for _, t := range tags {
		if strings.EqualFold(t.Tag, needle) {
			return t.Tag
		}
	}
	needleSlug := Slugify(needle)
	if needleSlug == "" {
		return ""
	}
	for _, t := range tags {
		if t.Slug != "" && t.Slug == needleSlug {
			return t.Tag
		}
	}
	return ""
}

func resolveCategoryFacet(categories []CategoryCount, raw string) string {
	needle := strings.TrimSpace(raw)
	if needle == "" {
		return ""
	}
	for _, cat := range categories {
		if strings.EqualFold(cat.Category, needle) {
			return cat.Category
		}
	}
	needleSlug := Slugify(needle)
	if needleSlug == "" {
		return ""
	}
	for _, cat := range categories {
		if cat.Slug != "" && cat.Slug == needleSlug {
			return cat.Category
		}
	}
	return ""
}

const (
	maxSearchTerms     = 16
	maxSearchTermRunes = 128
)

func buildSearchIndex(doc *Document) docSearchIndex {
	tags := make([]string, len(doc.Tags))
	for i, t := range doc.Tags {
		tags[i] = strings.ToLower(t)
	}
	return docSearchIndex{
		title: strings.ToLower(doc.Title),
		desc:  strings.ToLower(doc.Description),
		cat:   strings.ToLower(doc.Category),
		body:  strings.ToLower(doc.plainText),
		tags:  tags,
	}
}

func tokenizeQuery(q string) []string {
	raw := strings.Fields(q)
	if len(raw) == 0 {
		return nil
	}
	terms := make([]string, 0, min(len(raw), maxSearchTerms))
	seen := make(map[string]struct{}, min(len(raw), maxSearchTerms))
	for _, tok := range raw {
		if len(terms) >= maxSearchTerms {
			break
		}
		lower := strings.ToLower(tok)
		if lower == "" {
			continue
		}
		if runes := []rune(lower); len(runes) > maxSearchTermRunes {
			lower = string(runes[:maxSearchTermRunes])
		}
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		terms = append(terms, lower)
	}
	return terms
}

func (c *Collection) scoreDoc(doc *Document, terms []string) int {
	idx, ok := c.searchIdx[doc]
	if !ok {
		idx = buildSearchIndex(doc)
	}
	return scoreIndexedDoc(idx, terms)
}

func scoreIndexedDoc(idx docSearchIndex, terms []string) int {
	total := 0
	for _, term := range terms {
		score := 0
		if strings.Contains(idx.title, term) {
			score += 10
		}
		for _, t := range idx.tags {
			if strings.Contains(t, term) {
				score += 6
				break
			}
		}
		if strings.Contains(idx.cat, term) {
			score += 4
		}
		if strings.Contains(idx.desc, term) {
			score += 3
		}
		if strings.Contains(idx.body, term) {
			score += 1
		}
		if score == 0 {
			return 0
		}
		total += score
	}
	return total
}

func paginateSlice[T any](items []T, page, perPage int) Page[T] {
	if perPage <= 0 {
		perPage = DefaultPostsPerPage
	}
	total := len(items)
	pageCount := (total + perPage - 1) / perPage
	if pageCount < 1 {
		pageCount = 1
	}
	if page < 1 {
		page = 1
	}
	if page > pageCount {
		page = pageCount
	}
	start := (page - 1) * perPage
	end := start + perPage
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}
	slice := make([]T, end-start)
	copy(slice, items[start:end])

	return Page[T]{
		Items:     slice,
		Page:      page,
		PerPage:   perPage,
		PageCount: pageCount,
		Total:     total,
		HasPrev:   page > 1,
		HasNext:   page < pageCount,
	}
}

func humanizeSlug(slug string) string {
	leaf := slug
	if idx := strings.LastIndexByte(slug, '/'); idx >= 0 {
		leaf = slug[idx+1:]
	}
	parts := strings.FieldsFunc(leaf, func(r rune) bool { return r == '-' || r == '_' })
	for i, p := range parts {
		runes := []rune(p)
		if len(runes) > 0 {
			runes[0] = unicode.ToUpper(runes[0])
			parts[i] = string(runes)
		}
	}
	return strings.Join(parts, " ")
}

func validateSiteURL(raw string) (string, error) {
	u, err := parseBaseHTTPURL(raw, "site_url")
	if err != nil {
		return "", err
	}
	if u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", &Error{Kind: ErrKindInvalidConfig, Message: "site_url must not contain a query string or fragment"}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func validateFeedURL(raw string) (string, error) {
	u, err := parseBaseHTTPURL(raw, "feed_url")
	if err != nil {
		return "", err
	}
	if u.Fragment != "" {
		return "", &Error{Kind: ErrKindInvalidConfig, Message: "feed_url must not contain a fragment"}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func parseBaseHTTPURL(raw, field string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, &Error{Kind: ErrKindInvalidConfig, Message: field + " must not be empty"}
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return nil, &Error{Kind: ErrKindInvalidConfig, Message: field + " must not contain control characters"}
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, &Error{Kind: ErrKindInvalidConfig, Message: fmt.Sprintf("invalid %s %q: must use http:// or https:// with host", field, trimmed)}
	}
	if u.User != nil {
		return nil, &Error{Kind: ErrKindInvalidConfig, Message: field + " must not embed credentials"}
	}
	return u, nil
}

func normalizeBasePath(raw string) string {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	return "/" + trimmed
}

func joinURL(siteURL, basePath, slug string) string {
	site := strings.TrimRight(siteURL, "/")
	cleanSlug := strings.Trim(slug, "/")
	if cleanSlug != "" {
		parts := strings.Split(cleanSlug, "/")
		for i, seg := range parts {
			parts[i] = url.PathEscape(seg)
		}
		cleanSlug = strings.Join(parts, "/")
	}
	if basePath == "" {
		return site + "/" + cleanSlug
	}
	return site + basePath + "/" + cleanSlug
}
