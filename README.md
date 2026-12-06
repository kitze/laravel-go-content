# laravel-go-content

[![Go Reference](https://pkg.go.dev/badge/github.com/kitze/laravel-go-content.svg)](https://pkg.go.dev/github.com/kitze/laravel-go-content)
[![Go](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Zero-latency embedded Markdown and YAML frontmatter content engine for Laravel for Go: Goldmark GFM, TOC anchors, search, and RSS 2.0 / Atom 1.0 feeds.

Built for [Laravel for Go (`go.laravel.com`)](https://go.laravel.com).

## Installation

```bash
go get github.com/kitze/laravel-go-content
```

## Key Features

- Loads Markdown documents with YAML frontmatter directly from `embed.FS` for zero-latency reads.
- Goldmark GFM rendering with deduplicated heading TOC anchors, reading-time estimation, and excerpt generation.
- Built-in collection filtering, tag/category counts, full-text search, pagination, and adjacent post links.
- Generates spec-compliant RSS 2.0, Atom 1.0, and sitemap entries out of the box.

## Quick Start

Register the package in your Laravel for Go `bootstrap/app.go`:

```go
package bootstrap

import (
	"github.com/kitze/laravel-go-content"
	laravel "go.laravel.com"
)

func Options() laravel.Options {
	return laravel.Options{
		Packages: []laravel.Package{
			content.New(),
		},
	}
}

// Retrieve inside any handler:
// engine := content.From(r)
```

## Verification

```bash
go vet ./...
go test -race -count=1 ./...
```

## License

MIT — see [LICENSE](LICENSE).
