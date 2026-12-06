package content

import (
	"context"
	"io/fs"
	"strings"
	"sync"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// Config configures the content Laravel package and Engine.
type Config struct {
	// FS is an optional embedded fs.FS containing Markdown content files.
	FS fs.FS
	// Dir is an optional filesystem directory path (loaded when FS is nil).
	Dir string
	// IncludeDrafts controls whether drafts are included in default queries in non-production environments.
	// In production (APP_ENV=production), drafts are ALWAYS excluded from default queries and feeds.
	IncludeDrafts bool
	// Render controls Markdown parsing, HTML sanitization, typographer, excerpt length, and WPM.
	Render RenderOptions
	// Feed optionally configures automatic RSS 2.0 and Atom 1.0 feed generation & routes.
	Feed *FeedConfig
	// AtomFeedURL overrides Feed.FeedURL for the Atom 1.0 self-link (defaults to SiteURL + AtomPath).
	AtomFeedURL string
	// RSSPath sets the mounted RSS 2.0 route path when Feed is set (default "/rss.xml").
	RSSPath string
	// AtomPath sets the mounted Atom 1.0 route path when Feed is set (default "/atom.xml").
	AtomPath string
	// FeedCacheTTL controls Cache-Control max-age for feed HTTP responses (default 15m).
	FeedCacheTTL time.Duration
	// DisableFeedRoutes prevents mounting /rss.xml and /atom.xml automatically even when Feed != nil.
	DisableFeedRoutes bool
}

// Engine is the content service and Laravel Package.
// Install it via laravel.Options.Packages using New(...) and retrieve it with From(ctx).
type Engine struct {
	configure     []func(*Config)
	mu            sync.RWMutex
	cfg           Config
	collection    *Collection
	includeDrafts bool
	isProduction  bool
}

var _ laravel.Package = (*Engine)(nil)

// New creates a content Laravel package. Each configure callback runs after reading
// CONTENT_* environment variables during Register.
func New(configure ...func(*Config)) *Engine {
	return &Engine{configure: configure}
}

// Register loads the content collection (from Config.FS or Config.Dir), enforces draft exclusion
// in production, optionally mounts /rss.xml and /atom.xml routes, and registers *Engine in app.Services.
func (e *Engine) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{
		Dir:           env.String("CONTENT_DIR", ""),
		IncludeDrafts: env.Bool("CONTENT_INCLUDE_DRAFTS", false),
		Render: RenderOptions{
			AllowRawHTML:            env.Bool("CONTENT_ALLOW_RAW_HTML", false),
			Typographer:             env.Bool("CONTENT_SMART_PUNCTUATION", false),
			WordsPerMinute:          env.Int("CONTENT_WORDS_PER_MINUTE", DefaultWordsPerMinute),
			ExcerptMaxChars:         env.Int("CONTENT_EXCERPT_MAX_CHARS", DefaultExcerptMaxChars),
			RequireFrontmatterTitle: true,
		},
		RSSPath:      "/rss.xml",
		AtomPath:     "/atom.xml",
		FeedCacheTTL: time.Duration(env.Int("CONTENT_FEED_CACHE_TTL_SECS", int(DefaultFeedCacheTTL/time.Second))) * time.Second,
	}

	for _, change := range e.configure {
		if change != nil {
			change(&cfg)
		}
	}

	if strings.TrimSpace(cfg.RSSPath) == "" {
		cfg.RSSPath = "/rss.xml"
	}
	if strings.TrimSpace(cfg.AtomPath) == "" {
		cfg.AtomPath = "/atom.xml"
	}

	var (
		col *Collection
		err error
	)
	switch {
	case cfg.FS != nil:
		col, err = LoadFS(cfg.FS, cfg.Render)
	case strings.TrimSpace(cfg.Dir) != "":
		col, err = LoadDir(strings.TrimSpace(cfg.Dir), cfg.Render)
	default:
		col = Empty()
	}
	if err != nil {
		return err
	}

	isProd := false
	if appCfg := app.Config(); appCfg != nil && appCfg.App.Env == config.Production {
		isProd = true
	}

	// Enforce draft exclusion in production regardless of CONTENT_INCLUDE_DRAFTS.
	effectiveIncludeDrafts := cfg.IncludeDrafts && !isProd

	e.mu.Lock()
	e.cfg = cfg
	e.collection = col
	e.includeDrafts = effectiveIncludeDrafts
	e.isProduction = isProd
	e.mu.Unlock()

	app.Services(e)

	if cfg.Feed != nil && !cfg.DisableFeedRoutes {
		rssCfg := *cfg.Feed
		atomCfg := *cfg.Feed
		if strings.TrimSpace(cfg.AtomFeedURL) != "" {
			atomCfg.FeedURL = strings.TrimSpace(cfg.AtomFeedURL)
		} else if site, sErr := validateSiteURL(atomCfg.SiteURL); sErr == nil {
			atomCfg.FeedURL = site + "/" + strings.TrimLeft(cfg.AtomPath, "/")
		}
		rssPath := cfg.RSSPath
		atomPath := cfg.AtomPath
		ttl := cfg.FeedCacheTTL

		app.Bare(func(route *routing.Router, _ *config.Config) {
			route.Get(rssPath, func(r *web.Request) *web.Response {
				xml, err := e.Collection().ToRSS(rssCfg)
				if err != nil {
					return web.Fail(err)
				}
				return RSSResponse(xml, r, ttl)
			}).Name("content.rss")

			route.Get(atomPath, func(r *web.Request) *web.Response {
				xml, err := e.Collection().ToAtom(atomCfg)
				if err != nil {
					return web.Fail(err)
				}
				return AtomResponse(xml, r, ttl)
			}).Name("content.atom")
		})
	}

	return nil
}

// From returns the content *Engine registered with ctx's Laravel application.
func From(ctx context.Context) *Engine {
	return laravel.ServicesOf[*Engine](ctx)
}

// Collection returns the loaded immutable *Collection.
func (e *Engine) Collection() *Collection {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.collection == nil {
		return Empty()
	}
	return e.collection
}

// IncludeDrafts reports whether drafts are visible in default Engine queries (always false in production).
func (e *Engine) IncludeDrafts() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.includeDrafts
}

// List returns visible documents (excluding drafts in production).
func (e *Engine) List() []*Document {
	return e.Collection().Visible(e.IncludeDrafts())
}

// Get returns a visible document by slug (excluding drafts when IncludeDrafts() is false).
func (e *Engine) Get(slug string) (*Document, bool) {
	if e.IncludeDrafts() {
		return e.Collection().Get(slug)
	}
	return e.Collection().GetPublished(slug)
}

// Search searches visible documents (never returning drafts in production).
func (e *Engine) Search(query string) []*Document {
	return e.Collection().SearchWithDrafts(query, e.IncludeDrafts())
}

// Browse runs BrowseQuery while enforcing production draft exclusion.
func (e *Engine) Browse(query BrowseQuery) BrowseResult[*Document] {
	e.mu.RLock()
	isProd := e.isProduction
	defaultDrafts := e.includeDrafts
	e.mu.RUnlock()

	if isProd {
		query.IncludeDrafts = false
	} else if !query.IncludeDrafts {
		query.IncludeDrafts = defaultDrafts
	}
	return e.Collection().Browse(query)
}
