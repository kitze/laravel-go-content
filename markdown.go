package content

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

const (
	// DefaultWordsPerMinute is the average reading speed used for reading-time estimation.
	DefaultWordsPerMinute = 220
	// DefaultExcerptMaxChars is the default character budget for auto-generated excerpts.
	DefaultExcerptMaxChars = 180
	// DefaultFeedCacheTTL is the default Cache-Control max-age for RSS/Atom feed responses.
	DefaultFeedCacheTTL = 15 * time.Minute
	// DefaultPostsPerPage is the default page size for Browse and pagination helpers.
	DefaultPostsPerPage = 12
)

var excerptMarkers = []string{"<!-- more -->", "<!-- excerpt -->"}

// RenderOptions controls Markdown compilation, HTML safety, typographer, excerpts, and reading time.
type RenderOptions struct {
	// AllowRawHTML emits raw inline/block HTML verbatim when true (default false for XSS safety).
	AllowRawHTML bool
	// Typographer enables smart punctuation (curly quotes, em-dashes, ellipses).
	Typographer bool
	// WordsPerMinute sets the reading speed used to compute ReadingTimeMinutes (default 220).
	WordsPerMinute int
	// ExcerptMaxChars sets the max rune length of auto-generated excerpts (default 180).
	ExcerptMaxChars int
	// RequireFrontmatterTitle requires a title in frontmatter unless an H1 heading exists.
	RequireFrontmatterTitle bool
}

// DefaultRenderOptions returns safe production defaults for Markdown compilation.
func DefaultRenderOptions() RenderOptions {
	return RenderOptions{
		AllowRawHTML:            false,
		Typographer:             false,
		WordsPerMinute:          DefaultWordsPerMinute,
		ExcerptMaxChars:         DefaultExcerptMaxChars,
		RequireFrontmatterTitle: true,
	}
}

func (o RenderOptions) normalized() RenderOptions {
	if o.WordsPerMinute <= 0 {
		o.WordsPerMinute = DefaultWordsPerMinute
	}
	if o.ExcerptMaxChars < 32 {
		if o.ExcerptMaxChars <= 0 {
			o.ExcerptMaxChars = DefaultExcerptMaxChars
		} else {
			o.ExcerptMaxChars = 32
		}
	}
	return o
}

// Heading represents one heading extracted from Markdown for table-of-contents navigation.
type Heading struct {
	Level int    `json:"level"`
	Text  string `json:"text"`
	ID    string `json:"id"`
}

// RenderedMarkdown is the output produced by RenderMarkdown.
type RenderedMarkdown struct {
	HTML               string
	TOC                []Heading
	Excerpt            string
	PlainText          string
	WordCount          int
	ReadingTimeMinutes int
	FirstH1            string
}

// RenderMarkdown compiles GitHub Flavored Markdown (tables, strikethrough, task lists,
// autolinks, footnotes, optional typographer) to HTML via github.com/yuin/goldmark while
// extracting unique deduplicated heading IDs, TOC, plain text, excerpt, word count, and reading time.
func RenderMarkdown(markdown string, opts RenderOptions) (RenderedMarkdown, error) {
	opts = opts.normalized()

	src := []byte(markdown)
	md := buildGoldmark(opts)
	doc := md.Parser().Parse(text.NewReader(src))

	var (
		toc                  []Heading
		usedIDs              = make(map[string]int)
		firstH1              string
		plainBuf             strings.Builder
		firstParaBuf         strings.Builder
		inFirstPara          bool
		firstParaDone        bool
		inCodeBlock          bool
		hasExplicitExcerpt   bool
		explicitExcerptPlain string
		nodesToRemove        []ast.Node
	)

	appendSpace := func(b *strings.Builder) {
		if b.Len() == 0 {
			return
		}
		s := b.String()
		last := s[len(s)-1]
		if last != ' ' && last != '\n' {
			b.WriteByte(' ')
		}
	}
	appendNewline := func(b *strings.Builder) {
		if b.Len() == 0 {
			return
		}
		s := b.String()
		if s[len(s)-1] != '\n' {
			b.WriteByte('\n')
		}
	}

	// Walk AST to assign stable deduplicated heading anchor IDs, sanitize unsafe URLs,
	// detect standalone/inline HTML excerpt directives outside code contexts,
	// and collect plain text / first paragraph for word count & excerpt.
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch node := n.(type) {
		case *ast.HTMLBlock:
			if entering && isExcerptMarkerText(htmlBlockText(node, src)) {
				if !hasExplicitExcerpt {
					hasExplicitExcerpt = true
					explicitExcerptPlain = plainBuf.String()
				}
				nodesToRemove = append(nodesToRemove, node)
				return ast.WalkSkipChildren, nil
			}

		case *ast.RawHTML:
			if entering && isExcerptMarkerText(rawHTMLText(node, src)) {
				if !hasExplicitExcerpt {
					hasExplicitExcerpt = true
					explicitExcerptPlain = plainBuf.String()
				}
				nodesToRemove = append(nodesToRemove, node)
				return ast.WalkSkipChildren, nil
			}

		case *ast.Heading:
			if entering {
				headingText := strings.TrimSpace(extractNodePlainText(node, src))
				if node.Level == 1 && firstH1 == "" && headingText != "" {
					firstH1 = headingText
				}

				baseID := ""
				if attr, ok := node.AttributeString("id"); ok {
					switch v := attr.(type) {
					case []byte:
						baseID = sanitizeAttrToken(string(v))
					case string:
						baseID = sanitizeAttrToken(v)
					}
				}
				if baseID == "" {
					baseID = Slugify(headingText)
				}
				if baseID == "" {
					baseID = fmt.Sprintf("section-%d", len(toc)+1)
				}
				uniqueID := deduplicateID(baseID, usedIDs)
				node.SetAttributeString("id", []byte(uniqueID))

				toc = append(toc, Heading{
					Level: node.Level,
					Text:  headingText,
					ID:    uniqueID,
				})
				if headingText != "" {
					appendNewline(&plainBuf)
					plainBuf.WriteString(headingText)
					plainBuf.WriteByte('\n')
				}
				// Skip walking children for plain text since we already extracted heading text;
				// still sanitize any links inside the heading.
				if !opts.AllowRawHTML {
					sanitizeSubtreeLinks(node)
				}
				return ast.WalkSkipChildren, nil
			}

		case *ast.FencedCodeBlock, *ast.CodeBlock:
			inCodeBlock = entering
			return ast.WalkContinue, nil

		case *ast.Paragraph:
			if entering {
				if !firstParaDone && !inCodeBlock {
					inFirstPara = true
				}
			} else {
				if inFirstPara {
					inFirstPara = false
					if strings.TrimSpace(firstParaBuf.String()) != "" {
						firstParaDone = true
					}
				}
				appendNewline(&plainBuf)
			}

		case *ast.TextBlock:
			if !entering {
				appendNewline(&plainBuf)
			}

		case *ast.ListItem, *ast.Blockquote:
			if !entering {
				appendSpace(&plainBuf)
			}

		case *extast.TableCell:
			if !entering {
				appendSpace(&plainBuf)
			}

		case *extast.TableRow, *extast.TableHeader:
			if !entering {
				appendNewline(&plainBuf)
			}

		case *ast.Link:
			if entering && !opts.AllowRawHTML && !isSafeURL(string(node.Destination)) {
				node.Destination = []byte("#")
			}

		case *ast.Image:
			if entering && !opts.AllowRawHTML && !isSafeURL(string(node.Destination)) {
				node.Destination = []byte("")
			}

		case *ast.Text:
			if entering && !inCodeBlock {
				seg := string(node.Segment.Value(src))
				plainBuf.WriteString(seg)
				if inFirstPara {
					firstParaBuf.WriteString(seg)
				}
				if node.SoftLineBreak() || node.HardLineBreak() {
					plainBuf.WriteByte(' ')
					if inFirstPara {
						firstParaBuf.WriteByte(' ')
					}
				}
			}

		case *ast.String:
			if entering && !inCodeBlock {
				s := string(node.Value)
				plainBuf.WriteString(s)
				if inFirstPara {
					firstParaBuf.WriteString(s)
				}
			}

		case *ast.AutoLink:
			if entering && !inCodeBlock {
				lbl := string(node.Label(src))
				plainBuf.WriteString(lbl)
				if inFirstPara {
					firstParaBuf.WriteString(lbl)
				}
			}
		}
		return ast.WalkContinue, nil
	})

	for _, node := range nodesToRemove {
		if parent := node.Parent(); parent != nil {
			parent.RemoveChild(parent, node)
		}
	}

	var htmlBuf bytes.Buffer
	if err := md.Renderer().Render(&htmlBuf, src, doc); err != nil {
		return RenderedMarkdown{}, err
	}

	plainText := strings.TrimSpace(plainBuf.String())
	wordCount := countWords(plainText)
	readMins := int(math.Ceil(float64(wordCount) / float64(opts.WordsPerMinute)))
	if readMins < 1 {
		readMins = 1
	}

	var excerpt string
	switch {
	case hasExplicitExcerpt:
		excerpt = truncateExcerpt(explicitExcerptPlain, opts.ExcerptMaxChars)
	case strings.TrimSpace(firstParaBuf.String()) != "":
		excerpt = truncateExcerpt(firstParaBuf.String(), opts.ExcerptMaxChars)
	default:
		excerpt = truncateExcerpt(plainText, opts.ExcerptMaxChars)
	}

	if toc == nil {
		toc = []Heading{}
	}

	return RenderedMarkdown{
		HTML:               htmlBuf.String(),
		TOC:                toc,
		Excerpt:            excerpt,
		PlainText:          plainText,
		WordCount:          wordCount,
		ReadingTimeMinutes: readMins,
		FirstH1:            firstH1,
	}, nil
}

func buildGoldmark(opts RenderOptions) goldmark.Markdown {
	exts := []goldmark.Extender{
		extension.GFM,
		extension.Footnote,
	}
	if opts.Typographer {
		exts = append(exts, extension.Typographer)
	}

	var renderOpts []renderer.Option
	if opts.AllowRawHTML {
		renderOpts = append(renderOpts, html.WithUnsafe())
	}

	return goldmark.New(
		goldmark.WithExtensions(exts...),
		goldmark.WithParserOptions(parser.WithAttribute()),
		goldmark.WithRendererOptions(renderOpts...),
	)
}

func sanitizeSubtreeLinks(root ast.Node) {
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Link:
			if !isSafeURL(string(node.Destination)) {
				node.Destination = []byte("#")
			}
		case *ast.Image:
			if !isSafeURL(string(node.Destination)) {
				node.Destination = []byte("")
			}
		}
		return ast.WalkContinue, nil
	})
}

func extractNodePlainText(root ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Text:
			b.Write(node.Segment.Value(src))
			if node.SoftLineBreak() || node.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(node.Value)
		case *ast.AutoLink:
			b.Write(node.Label(src))
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

func htmlBlockText(node *ast.HTMLBlock, src []byte) string {
	var b strings.Builder
	lines := node.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		b.Write(seg.Value(src))
	}
	return b.String()
}

func rawHTMLText(node *ast.RawHTML, src []byte) string {
	var b strings.Builder
	for i := 0; i < node.Segments.Len(); i++ {
		seg := node.Segments.At(i)
		b.Write(seg.Value(src))
	}
	return b.String()
}

func isExcerptMarkerText(raw string) bool {
	trimmed := strings.TrimSpace(asciiLower(raw))
	for _, marker := range excerptMarkers {
		if trimmed == marker {
			return true
		}
	}
	return false
}

func deduplicateID(base string, used map[string]int) string {
	if used[base] == 0 {
		used[base] = 1
		return base
	}
	n := used[base]
	for {
		n++
		cand := fmt.Sprintf("%s-%d", base, n)
		if used[cand] == 0 {
			used[base] = n
			used[cand] = 1
			return cand
		}
	}
}

func sanitizeAttrToken(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if b.Len() >= 64 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isSafeURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" ||
		strings.HasPrefix(trimmed, "#") ||
		strings.HasPrefix(trimmed, "/") ||
		strings.HasPrefix(trimmed, "./") ||
		strings.HasPrefix(trimmed, "../") {
		return true
	}
	var cleaned strings.Builder
	for _, r := range trimmed {
		if !unicode.IsControl(r) && !unicode.IsSpace(r) {
			cleaned.WriteRune(unicode.ToLower(r))
		}
	}
	lower := cleaned.String()
	scheme, _, hasColon := strings.Cut(lower, ":")
	if !hasColon {
		return true
	}
	if strings.Contains(scheme, "/") {
		return true
	}
	switch scheme {
	case "http", "https", "mailto", "tel":
		return true
	default:
		return false
	}
}

// asciiLower folds only ASCII A-Z to a-z, preserving exact UTF-8 byte offsets.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func truncateExcerpt(input string, maxChars int) string {
	collapsed := strings.Join(strings.Fields(input), " ")
	runes := []rune(collapsed)
	if len(runes) <= maxChars {
		return collapsed
	}
	cut := maxChars - 1
	if cut <= 0 {
		return "…"
	}
	// Back off to nearest word boundary if it keeps at least half the budget.
	for i := cut; i >= cut/2 && i > 0; i-- {
		if runes[i-1] == ' ' {
			cut = i - 1
			break
		}
	}
	trimmed := strings.TrimRight(string(runes[:cut]), " \t\r\n,;:.-")
	return trimmed + "…"
}

func countWords(text string) int {
	count := 0
	for _, tok := range strings.Fields(text) {
		for _, r := range tok {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				count++
				break
			}
		}
	}
	return count
}
