// Package content provides a zero-latency embedded fs.FS GFM Markdown + YAML frontmatter
// content engine for Laravel Go applications (blogs, changelogs, and documentation sites).
//
// Features:
//   - Embedded fs.FS and directory Markdown loaders with YAML frontmatter (gopkg.in/yaml.v3)
//   - GitHub Flavored Markdown (tables, strikethrough, task lists, autolinks, footnotes, typographer)
//     via github.com/yuin/goldmark with automatic unique slugified heading IDs and TOC extraction
//   - Reading time estimation, excerpts, full-text/tag/category search & filtering, pagination,
//     related/adjacent navigation, and production draft exclusion
//   - Strictly escaped RSS 2.0 (/rss.xml) and Atom 1.0 (/atom.xml) XML feed generators with
//     ETag / 304 Not Modified HTTP response helpers and laravel.Package integration
package content

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// ErrorKind categorizes errors returned by the content package.
type ErrorKind int

const (
	ErrKindUnclosedFrontmatter ErrorKind = iota + 1
	ErrKindInvalidFrontmatter
	ErrKindMissingField
	ErrKindInvalidSlug
	ErrKindDuplicateSlug
	ErrKindPathEscape
	ErrKindInvalidConfig
)

// Sentinel errors for errors.Is checks.
var (
	ErrUnclosedFrontmatter = &Error{Kind: ErrKindUnclosedFrontmatter, Message: "unclosed YAML frontmatter delimiter"}
	ErrInvalidFrontmatter  = &Error{Kind: ErrKindInvalidFrontmatter, Message: "invalid YAML frontmatter"}
	ErrMissingField        = &Error{Kind: ErrKindMissingField, Message: "missing required frontmatter field"}
	ErrInvalidSlug         = &Error{Kind: ErrKindInvalidSlug, Message: "invalid content slug"}
	ErrDuplicateSlug       = &Error{Kind: ErrKindDuplicateSlug, Message: "duplicate content slug"}
	ErrPathEscape          = &Error{Kind: ErrKindPathEscape, Message: "content path escapes root directory"}
	ErrInvalidConfig       = &Error{Kind: ErrKindInvalidConfig, Message: "invalid content configuration"}
)

// Error is a typed content error implementing StatusCode() int for Laravel HTTP rendering.
type Error struct {
	Kind    ErrorKind
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "content error"
}

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Kind == e.Kind
}

func (e *Error) StatusCode() int {
	switch e.Kind {
	case ErrKindUnclosedFrontmatter, ErrKindInvalidFrontmatter, ErrKindMissingField, ErrKindInvalidSlug:
		return http.StatusUnprocessableEntity
	case ErrKindDuplicateSlug:
		return http.StatusConflict
	case ErrKindPathEscape:
		return http.StatusForbidden
	default:
		return http.StatusInternalServerError
	}
}

// Frontmatter holds parsed YAML frontmatter metadata for a content document.
type Frontmatter struct {
	Title       string         `json:"title"`
	Slug        string         `json:"slug"`
	Description string         `json:"description,omitempty"`
	Date        string         `json:"date,omitempty"`
	Updated     string         `json:"updated,omitempty"`
	Author      string         `json:"author,omitempty"`
	Tags        []string       `json:"tags"`
	Draft       bool           `json:"draft"`
	Cover       string         `json:"cover,omitempty"`
	Category    string         `json:"category,omitempty"`
	Extra       map[string]any `json:"extra"`
}

// SplitDocument holds the separated YAML frontmatter text and Markdown body.
type SplitDocument struct {
	FrontmatterYAML string
	HasFrontmatter  bool
	Body            string
}

// SplitFrontmatter splits optional leading YAML frontmatter delimited by "---" lines
// from the Markdown body. Handles UTF-8 BOM and both LF and CRLF line endings.
func SplitFrontmatter(sourceName, raw string) (SplitDocument, error) {
	input := strings.TrimPrefix(raw, "\uFEFF")

	var afterOpen string
	switch {
	case strings.HasPrefix(input, "---\n"):
		afterOpen = input[len("---\n"):]
	case strings.HasPrefix(input, "---\r\n"):
		afterOpen = input[len("---\r\n"):]
	case strings.TrimRight(input, "\r\n") == "---":
		return SplitDocument{}, &Error{
			Kind:    ErrKindUnclosedFrontmatter,
			Message: fmt.Sprintf("unclosed YAML frontmatter delimiter in %q", sourceName),
		}
	default:
		return SplitDocument{HasFrontmatter: false, Body: input}, nil
	}

	offset := 0
	for offset < len(afterOpen) {
		nl := strings.IndexByte(afterOpen[offset:], '\n')
		var segLen int
		if nl < 0 {
			segLen = len(afterOpen) - offset
		} else {
			segLen = nl + 1
		}
		line := strings.TrimRight(afterOpen[offset:offset+segLen], "\r\n")
		if line == "---" || line == "..." {
			return SplitDocument{
				FrontmatterYAML: afterOpen[:offset],
				HasFrontmatter:  true,
				Body:            afterOpen[offset+segLen:],
			}, nil
		}
		offset += segLen
	}

	return SplitDocument{}, &Error{
		Kind:    ErrKindUnclosedFrontmatter,
		Message: fmt.Sprintf("unclosed YAML frontmatter delimiter in %q", sourceName),
	}
}

// ParseFrontmatter parses a YAML frontmatter block using gopkg.in/yaml.v3 into Frontmatter.
// Recognizes standard fields, aliases (published -> !draft, image -> cover, updatedAt/updated_at -> updated,
// author string or {name: "..."} object), deduplicates tags case-insensitively, and preserves remaining keys in Extra.
func ParseFrontmatter(sourceName, yamlStr, defaultSlug string, requireTitle bool) (Frontmatter, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(yamlStr), &doc); err != nil {
		return Frontmatter{}, &Error{
			Kind:    ErrKindInvalidFrontmatter,
			Message: fmt.Sprintf("invalid YAML frontmatter in %q: %v", sourceName, err),
			Err:     err,
		}
	}

	rawMap := make(map[string]any)
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
		root := doc.Content[0]
		if root.Kind != yaml.ScalarNode || root.Tag != "!!null" {
			if root.Kind != yaml.MappingNode {
				return Frontmatter{}, &Error{
					Kind:    ErrKindInvalidFrontmatter,
					Message: fmt.Sprintf("invalid YAML frontmatter in %q: expected YAML mapping at top level", sourceName),
				}
			}
			budget := 0
			val, err := yamlNodeToValue(root, make(map[*yaml.Node]bool), &budget, 0)
			if err != nil {
				return Frontmatter{}, &Error{
					Kind:    ErrKindInvalidFrontmatter,
					Message: fmt.Sprintf("invalid YAML frontmatter in %q: %v", sourceName, err),
					Err:     err,
				}
			}
			m, ok := val.(map[string]any)
			if !ok {
				return Frontmatter{}, &Error{
					Kind:    ErrKindInvalidFrontmatter,
					Message: fmt.Sprintf("invalid YAML frontmatter in %q: expected YAML mapping", sourceName),
				}
			}
			rawMap = m
		}
	}

	title := takeOptionalString(rawMap, "title")
	if requireTitle && title == "" {
		return Frontmatter{}, &Error{
			Kind:    ErrKindMissingField,
			Message: fmt.Sprintf("missing or empty required field 'title' in %q", sourceName),
		}
	}

	rawSlug := takeOptionalString(rawMap, "slug")
	if rawSlug == "" {
		rawSlug = defaultSlug
	}
	if rawSlug == "" {
		rawSlug = DeriveSlugFromSource(sourceName)
	}
	slug, err := ValidateSlug(sourceName, rawSlug)
	if err != nil {
		return Frontmatter{}, err
	}

	description := takeOptionalString(rawMap, "description")
	date := takeOptionalString(rawMap, "date")
	updated := takeOptionalString(rawMap, "updated")
	if updated == "" {
		updated = takeOptionalString(rawMap, "updatedAt")
	}
	if updated == "" {
		updated = takeOptionalString(rawMap, "updated_at")
	}

	// Support string author or `{ name: "..." }` object (keeping full object in Extra).
	var author string
	if rawAuthor, exists := rawMap["author"]; exists {
		delete(rawMap, "author")
		switch v := rawAuthor.(type) {
		case string:
			author = strings.TrimSpace(v)
		case map[string]any:
			if name, ok := v["name"]; ok {
				author = scalarToString(name)
			}
			rawMap["author"] = v
		case nil:
		default:
			author = scalarToString(v)
			rawMap["author"] = v
		}
	}

	tags := takeTags(rawMap)

	// `draft` wins when explicitly present; otherwise `published: false` marks the doc as draft.
	draftVal, hasDraft, err := takeOptionalBool(sourceName, rawMap, "draft")
	if err != nil {
		return Frontmatter{}, err
	}
	pubVal, hasPub, err := takeOptionalBool(sourceName, rawMap, "published")
	if err != nil {
		return Frontmatter{}, err
	}
	draft := false
	switch {
	case hasDraft:
		draft = draftVal
	case hasPub:
		draft = !pubVal
	}

	cover := takeOptionalString(rawMap, "cover")
	if cover == "" {
		cover = takeOptionalString(rawMap, "image")
	}
	category := takeOptionalString(rawMap, "category")

	return Frontmatter{
		Title:       title,
		Slug:        slug,
		Description: description,
		Date:        date,
		Updated:     updated,
		Author:      author,
		Tags:        tags,
		Draft:       draft,
		Cover:       cover,
		Category:    category,
		Extra:       rawMap,
	}, nil
}

const (
	maxYAMLNodes = 10_000
	maxYAMLDepth = 64
)

// yamlNodeToValue preserves ISO date scalars verbatim as strings (unlike yaml.Unmarshal into any,
// which converts YYYY-MM-DD into time.Time), while guarding against alias cycles, exponential
// alias expansion, duplicate keys, and properly resolving YAML merge ("<<") keys.
func yamlNodeToValue(node *yaml.Node, inFlight map[*yaml.Node]bool, budget *int, depth int) (any, error) {
	if node == nil {
		return nil, nil
	}
	if depth > maxYAMLDepth {
		return nil, fmt.Errorf("YAML nesting exceeds maximum depth %d", maxYAMLDepth)
	}
	*budget++
	if *budget > maxYAMLNodes {
		return nil, fmt.Errorf("YAML expansion exceeds maximum node limit %d", maxYAMLNodes)
	}
	if node.Kind == yaml.AliasNode {
		if node.Alias == nil {
			return nil, nil
		}
		if inFlight[node.Alias] {
			return nil, fmt.Errorf("cyclic YAML alias %q", node.Value)
		}
		inFlight[node.Alias] = true
		val, err := yamlNodeToValue(node.Alias, inFlight, budget, depth+1)
		delete(inFlight, node.Alias)
		return val, err
	}
	switch node.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(node.Content)/2)
		explicit := make(map[string]bool, len(node.Content)/2)
		var merges []map[string]any

		for i := 0; i+1 < len(node.Content); i += 2 {
			keyNode := node.Content[i]
			valNode := node.Content[i+1]

			if keyNode.Kind == yaml.ScalarNode && keyNode.Tag == "!!merge" {
				mergedVal, err := yamlNodeToValue(valNode, inFlight, budget, depth+1)
				if err != nil {
					return nil, err
				}
				switch mv := mergedVal.(type) {
				case map[string]any:
					merges = append(merges, mv)
				case []any:
					for _, elem := range mv {
						em, ok := elem.(map[string]any)
						if !ok {
							return nil, fmt.Errorf("YAML merge sequence element must be a mapping")
						}
						merges = append(merges, em)
					}
				case nil:
				default:
					return nil, fmt.Errorf("YAML merge value must be a mapping or sequence of mappings")
				}
				continue
			}

			keyVal, err := yamlNodeToValue(keyNode, inFlight, budget, depth+1)
			if err != nil {
				return nil, err
			}
			k := scalarToString(keyVal)
			if k == "" {
				k = keyNode.Value
			}
			if explicit[k] {
				return nil, fmt.Errorf("duplicate YAML key %q", k)
			}
			v, err := yamlNodeToValue(valNode, inFlight, budget, depth+1)
			if err != nil {
				return nil, err
			}
			explicit[k] = true
			m[k] = v
		}
		// Apply merged mappings in order; earlier merges and explicit keys take precedence.
		for _, mm := range merges {
			for k, v := range mm {
				if _, exists := m[k]; !exists {
					m[k] = v
				}
			}
		}
		return m, nil
	case yaml.SequenceNode:
		arr := make([]any, 0, len(node.Content))
		for _, item := range node.Content {
			v, err := yamlNodeToValue(item, inFlight, budget, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		return arr, nil
	case yaml.ScalarNode:
		switch node.Tag {
		case "!!null":
			return nil, nil
		case "!!bool":
			b, err := strconv.ParseBool(strings.ToLower(node.Value))
			if err == nil {
				return b, nil
			}
			return node.Value, nil
		case "!!int":
			if i, err := strconv.ParseInt(node.Value, 0, 64); err == nil {
				return i, nil
			}
			return node.Value, nil
		case "!!float":
			if f, err := strconv.ParseFloat(node.Value, 64); err == nil {
				return f, nil
			}
			return node.Value, nil
		default:
			// Includes !!str and !!timestamp: preserve verbatim string!
			return node.Value, nil
		}
	default:
		return nil, nil
	}
}

func takeOptionalString(m map[string]any, key string) string {
	val, ok := m[key]
	if !ok {
		return ""
	}
	delete(m, key)
	return scalarToString(val)
}

func scalarToString(v any) string {
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	case int64:
		return strconv.FormatInt(s, 10)
	case int:
		return strconv.Itoa(s)
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(s)
	default:
		return ""
	}
}

func takeOptionalBool(sourceName string, m map[string]any, key string) (bool, bool, error) {
	val, ok := m[key]
	if !ok {
		return false, false, nil
	}
	delete(m, key)
	if val == nil {
		return false, false, nil
	}
	switch b := val.(type) {
	case bool:
		return b, true, nil
	case int64:
		if b == 1 {
			return true, true, nil
		}
		if b == 0 {
			return false, true, nil
		}
	case int:
		if b == 1 {
			return true, true, nil
		}
		if b == 0 {
			return false, true, nil
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "true", "yes", "1":
			return true, true, nil
		case "false", "no", "0":
			return false, true, nil
		}
	}
	return false, false, &Error{
		Kind:    ErrKindInvalidFrontmatter,
		Message: fmt.Sprintf("invalid boolean value %v for field %q in %q", val, key, sourceName),
	}
}

func takeTags(m map[string]any) []string {
	raw, ok := m["tags"]
	if !ok {
		return []string{}
	}
	delete(m, "tags")

	tags := make([]string, 0)
	addUnique := func(candidate string) {
		trimmed := strings.TrimSpace(candidate)
		if trimmed == "" {
			return
		}
		for _, existing := range tags {
			if strings.EqualFold(existing, trimmed) {
				return
			}
		}
		tags = append(tags, trimmed)
	}

	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			addUnique(scalarToString(item))
		}
	case string:
		for _, part := range strings.Split(v, ",") {
			addUnique(part)
		}
	}
	return tags
}

// DeriveSlugFromSource derives a URL slug from a relative file path
// (e.g. "docs/Getting Started.mdx" -> "docs/getting-started").
func DeriveSlugFromSource(sourceName string) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(sourceName), "\\", "/")
	stripped := strings.Trim(strings.TrimPrefix(normalized, "./"), "/")

	withoutExt := stripped
	for _, ext := range []string{".mdx", ".markdown", ".md"} {
		if strings.HasSuffix(strings.ToLower(withoutExt), ext) {
			withoutExt = withoutExt[:len(withoutExt)-len(ext)]
			break
		}
	}

	var segs []string
	for _, part := range strings.Split(withoutExt, "/") {
		if part == "" || part == "." || part == ".." {
			continue
		}
		if slug := Slugify(part); slug != "" {
			segs = append(segs, slug)
		}
	}
	return strings.Join(segs, "/")
}

// ValidateSlug validates a content slug, rejecting empty values, path traversal (".."),
// whitespace, control characters, and query/fragment syntax.
func ValidateSlug(sourceName, raw string) (string, error) {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", &Error{
			Kind:    ErrKindInvalidSlug,
			Message: fmt.Sprintf("invalid slug %q in %q: slug must not be empty", raw, sourceName),
		}
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '?' || r == '#' || r == '\\' {
			return "", &Error{
				Kind:    ErrKindInvalidSlug,
				Message: fmt.Sprintf("invalid slug %q in %q: contains forbidden characters", raw, sourceName),
			}
		}
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", &Error{
				Kind:    ErrKindInvalidSlug,
				Message: fmt.Sprintf("invalid slug %q in %q: contains empty or relative path segments", raw, sourceName),
			}
		}
	}
	return trimmed, nil
}

// Slugify converts arbitrary text into a lowercase URL/anchor-safe kebab-case slug,
// preserving Unicode letters/digits and collapsing punctuation/whitespace into single hyphens.
func Slugify(input string) string {
	var b strings.Builder
	b.Grow(len(input))
	lastDash := false

	for _, r := range input {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
			lastDash = false
		} else if (r == '-' || r == '_' || r == '/' || unicode.IsSpace(r)) && !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}
