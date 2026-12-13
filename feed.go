package content

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	stdmail "net/mail"
	"strings"
	"time"

	"go.laravel.com/web"
)

// FeedConfig configures RSS 2.0 and Atom 1.0 XML feed generation.
type FeedConfig struct {
	Title           string
	SiteURL         string
	BasePath        string
	FeedURL         string
	Description     string
	Language        string
	DefaultAuthor   string
	Copyright       string
	MaxItems        int // 0 means default (50); < 0 means unlimited
	IncludeFullHTML bool
}

// DefaultFeedConfig returns a FeedConfig with sensible defaults (language "en", MaxItems 50, full HTML enabled).
func DefaultFeedConfig(title, siteURL, basePath, feedURL, description string) FeedConfig {
	return FeedConfig{
		Title:           title,
		SiteURL:         siteURL,
		BasePath:        basePath,
		FeedURL:         feedURL,
		Description:     description,
		Language:        "en",
		MaxItems:        50,
		IncludeFullHTML: true,
	}
}

// ToRSS generates a valid RSS 2.0 XML feed for published documents in c (drafts are always excluded).
func (c *Collection) ToRSS(cfg FeedConfig) (string, error) {
	return RenderRSS(c.publishedInternal(), cfg)
}

// ToAtom generates a valid Atom 1.0 XML feed for published documents in c (drafts are always excluded).
func (c *Collection) ToAtom(cfg FeedConfig) (string, error) {
	return RenderAtom(c.publishedInternal(), cfg)
}

// RenderRSS renders a valid, strictly escaped RSS 2.0 XML feed with RFC1123Z dates.
// Draft documents are filtered out automatically even if passed directly.
func RenderRSS(documents []*Document, cfg FeedConfig) (string, error) {
	siteURL, err := validateSiteURL(cfg.SiteURL)
	if err != nil {
		return "", err
	}
	feedURL, err := validateFeedURL(cfg.FeedURL)
	if err != nil {
		return "", err
	}
	basePath := normalizeBasePath(cfg.BasePath)
	channelLink := siteURL + basePath

	items := filterAndLimitFeedDocs(documents, cfg.MaxItems)

	var xml strings.Builder
	xml.Grow(4096)
	xml.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	xml.WriteString("<rss version=\"2.0\" xmlns:atom=\"http://www.w3.org/2005/Atom\" xmlns:content=\"http://purl.org/rss/1.0/modules/content/\" xmlns:dc=\"http://purl.org/dc/elements/1.1/\">\n")
	xml.WriteString("  <channel>\n")
	fmt.Fprintf(&xml, "    <title>%s</title>\n", EscapeXML(cfg.Title))
	fmt.Fprintf(&xml, "    <link>%s</link>\n", EscapeXML(channelLink))
	fmt.Fprintf(&xml, "    <description>%s</description>\n", EscapeXML(cfg.Description))
	if lang := strings.TrimSpace(cfg.Language); lang != "" {
		fmt.Fprintf(&xml, "    <language>%s</language>\n", EscapeXML(lang))
	}
	fmt.Fprintf(&xml, "    <atom:link href=\"%s\" rel=\"self\" type=\"application/rss+xml\"/>\n", EscapeXML(feedURL))
	if cp := strings.TrimSpace(cfg.Copyright); cp != "" {
		fmt.Fprintf(&xml, "    <copyright>%s</copyright>\n", EscapeXML(cp))
	}
	if latest, ok := latestTimestamp(items); ok {
		fmt.Fprintf(&xml, "    <lastBuildDate>%s</lastBuildDate>\n", EscapeXML(latest.UTC().Format(time.RFC1123Z)))
	}

	for _, doc := range items {
		link := joinURL(siteURL, basePath, doc.Slug)
		xml.WriteString("    <item>\n")
		fmt.Fprintf(&xml, "      <title>%s</title>\n", EscapeXML(doc.Title))
		fmt.Fprintf(&xml, "      <link>%s</link>\n", EscapeXML(link))
		fmt.Fprintf(&xml, "      <guid isPermaLink=\"true\">%s</guid>\n", EscapeXML(link))
		if ts, ok := parseContentTimestamp(doc.Date); ok {
			fmt.Fprintf(&xml, "      <pubDate>%s</pubDate>\n", EscapeXML(ts.UTC().Format(time.RFC1123Z)))
		}
		author := strings.TrimSpace(doc.Author)
		if author == "" {
			author = strings.TrimSpace(cfg.DefaultAuthor)
		}
		if author != "" {
			if _, err := stdmail.ParseAddress(author); err == nil {
				fmt.Fprintf(&xml, "      <author>%s</author>\n", EscapeXML(author))
			} else {
				fmt.Fprintf(&xml, "      <dc:creator>%s</dc:creator>\n", EscapeXML(author))
			}
		}
		if doc.Category != "" {
			fmt.Fprintf(&xml, "      <category>%s</category>\n", EscapeXML(doc.Category))
		}
		for _, tag := range doc.Tags {
			fmt.Fprintf(&xml, "      <category>%s</category>\n", EscapeXML(tag))
		}
		fmt.Fprintf(&xml, "      <description>%s</description>\n", EscapeXML(doc.SummaryText()))
		if cfg.IncludeFullHTML && doc.HTML != "" {
			fmt.Fprintf(&xml, "      <content:encoded><![CDATA[%s]]></content:encoded>\n", escapeCDATA(doc.HTML))
		}
		xml.WriteString("    </item>\n")
	}

	xml.WriteString("  </channel>\n")
	xml.WriteString("</rss>\n")
	return xml.String(), nil
}

const atomEpochFallback = "1970-01-01T00:00:00Z"

// RenderAtom renders a valid, strictly escaped Atom 1.0 XML feed with RFC3339 UTC dates.
// Draft documents are filtered out automatically even if passed directly.
func RenderAtom(documents []*Document, cfg FeedConfig) (string, error) {
	siteURL, err := validateSiteURL(cfg.SiteURL)
	if err != nil {
		return "", err
	}
	feedURL, err := validateFeedURL(cfg.FeedURL)
	if err != nil {
		return "", err
	}
	basePath := normalizeBasePath(cfg.BasePath)
	channelLink := siteURL + basePath

	items := filterAndLimitFeedDocs(documents, cfg.MaxItems)
	feedUpdated := atomEpochFallback
	if latest, ok := latestTimestamp(items); ok {
		feedUpdated = latest.UTC().Format(time.RFC3339)
	}

	var xml strings.Builder
	xml.Grow(4096)
	xml.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	xml.WriteString("<feed xmlns=\"http://www.w3.org/2005/Atom\">\n")
	fmt.Fprintf(&xml, "  <id>%s</id>\n", EscapeXML(feedURL))
	fmt.Fprintf(&xml, "  <title>%s</title>\n", EscapeXML(cfg.Title))
	if desc := strings.TrimSpace(cfg.Description); desc != "" {
		fmt.Fprintf(&xml, "  <subtitle>%s</subtitle>\n", EscapeXML(desc))
	}
	fmt.Fprintf(&xml, "  <updated>%s</updated>\n", EscapeXML(feedUpdated))
	fmt.Fprintf(&xml, "  <link href=\"%s\" rel=\"self\" type=\"application/atom+xml\"/>\n", EscapeXML(feedURL))
	fmt.Fprintf(&xml, "  <link href=\"%s\" rel=\"alternate\" type=\"text/html\"/>\n", EscapeXML(channelLink))
	feedAuthor := strings.TrimSpace(cfg.DefaultAuthor)
	if feedAuthor == "" {
		// RFC 4287 §4.1.1: feed must carry an author if any entry omits one.
		for _, doc := range items {
			if strings.TrimSpace(doc.Author) == "" {
				feedAuthor = strings.TrimSpace(cfg.Title)
				if feedAuthor == "" {
					feedAuthor = "Unknown"
				}
				break
			}
		}
	}
	if feedAuthor != "" {
		xml.WriteString("  <author>\n")
		fmt.Fprintf(&xml, "    <name>%s</name>\n", EscapeXML(feedAuthor))
		xml.WriteString("  </author>\n")
	}
	if cp := strings.TrimSpace(cfg.Copyright); cp != "" {
		fmt.Fprintf(&xml, "  <rights>%s</rights>\n", EscapeXML(cp))
	}

	for _, doc := range items {
		link := joinURL(siteURL, basePath, doc.Slug)
		entryUpdated := atomEpochFallback
		if ts, ok := parseContentTimestamp(doc.LastModified()); ok {
			entryUpdated = ts.UTC().Format(time.RFC3339)
		}

		xml.WriteString("  <entry>\n")
		fmt.Fprintf(&xml, "    <id>%s</id>\n", EscapeXML(link))
		fmt.Fprintf(&xml, "    <title>%s</title>\n", EscapeXML(doc.Title))
		fmt.Fprintf(&xml, "    <link href=\"%s\" rel=\"alternate\" type=\"text/html\"/>\n", EscapeXML(link))
		fmt.Fprintf(&xml, "    <updated>%s</updated>\n", EscapeXML(entryUpdated))
		if ts, ok := parseContentTimestamp(doc.Date); ok {
			fmt.Fprintf(&xml, "    <published>%s</published>\n", EscapeXML(ts.UTC().Format(time.RFC3339)))
		}
		author := strings.TrimSpace(doc.Author)
		if author == "" {
			author = strings.TrimSpace(cfg.DefaultAuthor)
		}
		if author != "" {
			xml.WriteString("    <author>\n")
			fmt.Fprintf(&xml, "      <name>%s</name>\n", EscapeXML(author))
			xml.WriteString("    </author>\n")
		}
		if doc.Category != "" {
			fmt.Fprintf(&xml, "    <category term=\"%s\"/>\n", EscapeXML(doc.Category))
		}
		for _, tag := range doc.Tags {
			fmt.Fprintf(&xml, "    <category term=\"%s\"/>\n", EscapeXML(tag))
		}
		fmt.Fprintf(&xml, "    <summary>%s</summary>\n", EscapeXML(doc.SummaryText()))
		if cfg.IncludeFullHTML && doc.HTML != "" {
			fmt.Fprintf(&xml, "    <content type=\"html\">%s</content>\n", EscapeXML(doc.HTML))
		}
		xml.WriteString("  </entry>\n")
	}

	xml.WriteString("</feed>\n")
	return xml.String(), nil
}

// ComputeETag computes a deterministic strong quoted SHA-256 ETag ("<32-hex>").
func ComputeETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// RSSResponse builds a Laravel *web.Response serving RSS 2.0 XML with strong ETag,
// If-None-Match 304 Not Modified handling, Cache-Control, and X-Content-Type-Options: nosniff.
func RSSResponse(xml string, r *web.Request, maxAge time.Duration) *web.Response {
	return feedXMLResponse(xml, "application/rss+xml; charset=utf-8", r, maxAge)
}

// AtomResponse builds a Laravel *web.Response serving Atom 1.0 XML with strong ETag,
// If-None-Match 304 Not Modified handling, Cache-Control, and X-Content-Type-Options: nosniff.
func AtomResponse(xml string, r *web.Request, maxAge time.Duration) *web.Response {
	return feedXMLResponse(xml, "application/atom+xml; charset=utf-8", r, maxAge)
}

func feedXMLResponse(xmlBody, contentType string, r *web.Request, maxAge time.Duration) *web.Response {
	etag := ComputeETag([]byte(xmlBody))
	secs := int64(maxAge / time.Second)
	cacheControl := "public, max-age=0, must-revalidate"
	if secs > 0 {
		cacheControl = fmt.Sprintf("public, max-age=%d", secs)
	}

	if r != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		for _, headerVal := range r.Header.Values("If-None-Match") {
			if etagMatches(headerVal, etag) {
				return web.Text("").
					WithStatus(http.StatusNotModified).
					WithHeader("ETag", etag).
					WithHeader("Cache-Control", cacheControl).
					WithHeader("X-Content-Type-Options", "nosniff")
			}
		}
	}

	return web.Text(xmlBody).
		WithStatus(http.StatusOK).
		WithHeader("Content-Type", contentType).
		WithHeader("ETag", etag).
		WithHeader("Cache-Control", cacheControl).
		WithHeader("X-Content-Type-Options", "nosniff")
}

func etagMatches(headerValue, target string) bool {
	trimmed := strings.TrimSpace(headerValue)
	if trimmed == "*" {
		return true
	}
	for _, part := range strings.Split(trimmed, ",") {
		cand := strings.TrimSpace(part)
		cand = strings.TrimPrefix(cand, "W/")
		if cand == target {
			return true
		}
	}
	return false
}

func filterAndLimitFeedDocs(docs []*Document, maxItems int) []*Document {
	limit := maxItems
	if limit == 0 {
		limit = 50
	}
	out := make([]*Document, 0, len(docs))
	for _, d := range docs {
		if d == nil || !d.IsPublished() {
			continue
		}
		out = append(out, d)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func latestTimestamp(docs []*Document) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, d := range docs {
		if ts, ok := parseContentTimestamp(d.LastModified()); ok {
			if !found || ts.After(latest) {
				latest = ts
				found = true
			}
		}
	}
	return latest, found
}

func parseContentTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05-0700",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if ts, err := time.Parse(layout, trimmed); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}

// EscapeXML escapes XML 1.0 special characters (&, <, >, ", ') and strips invalid XML 1.0 control chars.
func EscapeXML(input string) string {
	var b strings.Builder
	b.Grow(len(input))
	for _, r := range input {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			if isValidXMLChar(r) {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func escapeCDATA(input string) string {
	var b strings.Builder
	b.Grow(len(input))
	for _, r := range input {
		if isValidXMLChar(r) {
			b.WriteRune(r)
		}
	}
	return strings.ReplaceAll(b.String(), "]]>", "]]]]><![CDATA[>")
}

func isValidXMLChar(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D ||
		(r >= 0x20 && r <= 0xD7FF) ||
		(r >= 0xE000 && r <= 0xFFFD) ||
		(r >= 0x10000 && r <= 0x10FFFF)
}
