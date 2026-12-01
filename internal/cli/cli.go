// Package cli implements the stckcraw command-line interface.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/fabianoflorentino/stckcraw/internal/brapi"
	"github.com/fabianoflorentino/stckcraw/internal/crawler"
	"github.com/fabianoflorentino/stckcraw/internal/dashboard"
	"github.com/fabianoflorentino/stckcraw/internal/export"
	"github.com/fabianoflorentino/stckcraw/internal/marketdata"
	"github.com/fabianoflorentino/stckcraw/internal/marketindex"
)

// Process exit codes.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

// Version is the build version, injected through -ldflags.
var Version = "dev"

type options struct {
	outDir             string
	market             string
	securityType       string
	index              string
	pageSize           int
	concurrency        int
	format             export.Format
	pageURL            string
	baseURL            string
	apiKey             string
	requestTimeout     time.Duration
	maxPages           int
	list               bool
	showVersion        bool
	variants           []marketdata.Variant
	dashboard          bool
	dashboardLimit     int
	brapiBaseURL       string
	yahooBaseURL       string
	indicesFallbackURL string
	historyFallbackURL string
	smallCaps          bool
	noCrypto           bool
	noIndices          bool
}

type usageError struct {
	err error
}

func (e usageError) Error() string { return e.err.Error() }

func (e usageError) Unwrap() error { return e.err }

// Run executes the CLI and returns the process exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, err := parse(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}

		writeFormat(stderr, "stckcraw: %v\n", err)

		var usageErr usageError
		if errors.As(err, &usageErr) {
			return ExitUsage
		}

		return ExitError
	}

	if opts.showVersion {
		writeFormat(stdout, "stckcraw %s\n", Version)
		return ExitOK
	}

	if err := run(ctx, opts, stdout, stderr); err != nil {
		writeFormat(stderr, "stckcraw: %v\n", err)
		return ExitError
	}

	return ExitOK
}

func parse(args []string, stderr io.Writer) (options, error) {
	flags := flag.NewFlagSet("stckcraw", flag.ContinueOnError)
	flags.SetOutput(stderr)

	var (
		outDir             = flags.String("out", "data", "output directory for CSV files or dashboard JSON")
		market             = flags.String("market", "all", "market: b3, nasdaq, nyse or all")
		securityType       = flags.String("type", "all", "B3 security type: all, acao, fii, fip, bdr, etf or unit")
		index              = flags.String("index", "all", "B3 index: all or a code such as IBOV")
		pageSize           = flags.Int("page-size", 100, "quotes requested per API page")
		concurrency        = flags.Int("concurrency", 4, "variants fetched in parallel")
		formatArg          = flags.String("format", "site", "CSV format: site or raw")
		pageURL            = flags.String("page-url", marketdata.DefaultPageURL, "page used to discover the API credentials")
		baseURL            = flags.String("base-url", "", "override the market data API base URL")
		apiKey             = flags.String("api-key", "", "override the market data API subscription key")
		requestTimeout     = flags.Duration("request-timeout", 30*time.Second, "timeout for each HTTP request")
		maxPages           = flags.Int("max-pages", 1000, "maximum pages fetched per variant")
		list               = flags.Bool("list", false, "list variants and exit")
		showVersion        = flags.Bool("version", false, "print version and exit")
		dashboardMode      = flags.Bool("dashboard", false, "generate the dashboard JSON instead of CSV")
		dashboardLimit     = flags.Int("limit", 10, "items per dashboard group")
		brapiBaseURL       = flags.String("brapi-base-url", brapi.DefaultBaseURL, "brapi.dev API base URL")
		yahooBaseURL       = flags.String("yahoo-base-url", marketindex.DefaultBaseURL, "Yahoo Finance index API base URL")
		indicesFallbackURL = flags.String("indices-fallback-url", "https://stckcraw.fabianoflorentino.workers.dev/data/latest.json", "last known-good snapshot used when Yahoo rate-limits")
		historyFallbackURL = flags.String("history-fallback-url", "https://stckcraw-dispatch.fabianoflorentino.workers.dev/history", "Worker history endpoint used when Yahoo Spark is unavailable")
		smallCaps          = flags.Bool("small-caps", true, "include a Small caps group filtered by market cap")
		noCrypto           = flags.Bool("no-crypto", false, "skip crypto cards")
		noIndices          = flags.Bool("no-indices", false, "skip market index cards")
	)

	flags.Usage = func() {
		writeLine(stderr, "Usage: stckcraw [flags]")
		writeLine(stderr)
		writeLine(stderr, "Downloads InfoMoney altas/baixas leaderboards as CSV or generates the dashboard JSON.")
		writeLine(stderr)
		writeLine(stderr, "Flags:")
		flags.PrintDefaults()
	}

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return options{}, err
		}
		return options{}, usageError{err}
	}

	if flags.NArg() > 0 {
		return options{}, usageError{fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))}
	}
	if strings.TrimSpace(*outDir) == "" {
		return options{}, usageError{errors.New("output directory must not be empty")}
	}
	if *requestTimeout <= 0 {
		return options{}, usageError{fmt.Errorf("request timeout must be positive, got %s", *requestTimeout)}
	}

	if *dashboardMode {
		if *list {
			return options{}, usageError{errors.New("-list and -dashboard are mutually exclusive")}
		}
		if *dashboardLimit <= 0 {
			return options{}, usageError{fmt.Errorf("dashboard limit must be positive, got %d", *dashboardLimit)}
		}

		parsed, err := url.Parse(*brapiBaseURL)
		if err != nil {
			return options{}, usageError{fmt.Errorf("parse brapi base URL: %w", err)}
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return options{}, usageError{fmt.Errorf("brapi base URL scheme must be http or https, got %q", parsed.Scheme)}
		}
		if parsed.Host == "" {
			return options{}, usageError{errors.New("brapi base URL must include a host")}
		}

		parsed, err = url.Parse(*yahooBaseURL)
		if err != nil {
			return options{}, usageError{fmt.Errorf("parse Yahoo base URL: %w", err)}
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return options{}, usageError{fmt.Errorf("yahoo base URL scheme must be http or https, got %q", parsed.Scheme)}
		}
		if parsed.Host == "" {
			return options{}, usageError{errors.New("yahoo base URL must include a host")}
		}

		if strings.TrimSpace(*historyFallbackURL) != "" {
			parsed, err = url.Parse(*historyFallbackURL)
			if err != nil {
				return options{}, usageError{fmt.Errorf("parse history fallback URL: %w", err)}
			}
			if parsed.Scheme != "http" && parsed.Scheme != "https" {
				return options{}, usageError{fmt.Errorf("history fallback URL scheme must be http or https, got %q", parsed.Scheme)}
			}
			if parsed.Host == "" {
				return options{}, usageError{errors.New("history fallback URL must include a host")}
			}
		}

		return options{
			outDir:             *outDir,
			requestTimeout:     *requestTimeout,
			showVersion:        *showVersion,
			dashboard:          true,
			dashboardLimit:     *dashboardLimit,
			brapiBaseURL:       *brapiBaseURL,
			yahooBaseURL:       *yahooBaseURL,
			indicesFallbackURL: *indicesFallbackURL,
			historyFallbackURL: *historyFallbackURL,
			smallCaps:          *smallCaps,
			noCrypto:           *noCrypto,
			noIndices:          *noIndices,
		}, nil
	}

	if strings.TrimSpace(*pageURL) == "" {
		return options{}, usageError{errors.New("page URL must not be empty")}
	}
	if *pageSize <= 0 {
		return options{}, usageError{fmt.Errorf("page size must be positive, got %d", *pageSize)}
	}
	if *concurrency <= 0 {
		return options{}, usageError{fmt.Errorf("concurrency must be positive, got %d", *concurrency)}
	}
	if *maxPages <= 0 {
		return options{}, usageError{fmt.Errorf("max pages must be positive, got %d", *maxPages)}
	}
	if *baseURL != "" {
		parsed, err := url.Parse(*baseURL)
		if err != nil {
			return options{}, usageError{fmt.Errorf("parse base URL: %w", err)}
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return options{}, usageError{fmt.Errorf("base URL scheme must be http or https, got %q", parsed.Scheme)}
		}
	}

	variants, err := marketdata.SelectVariants(*market, *securityType, *index)
	if err != nil {
		return options{}, usageError{err}
	}

	format, err := export.ParseFormat(*formatArg)
	if err != nil {
		return options{}, usageError{err}
	}

	return options{
		outDir:         *outDir,
		market:         *market,
		securityType:   *securityType,
		index:          *index,
		pageSize:       *pageSize,
		concurrency:    *concurrency,
		format:         format,
		pageURL:        *pageURL,
		baseURL:        *baseURL,
		apiKey:         *apiKey,
		requestTimeout: *requestTimeout,
		maxPages:       *maxPages,
		list:           *list,
		showVersion:    *showVersion,
		variants:       variants,
	}, nil
}

func run(ctx context.Context, opts options, stdout, stderr io.Writer) error {
	if opts.list {
		for _, variant := range opts.variants {
			writeFormat(stdout, "%-14s %s\n", variant.Slug(), variant.Label())
		}
		return nil
	}

	if opts.dashboard {
		return runDashboard(ctx, opts, stdout, stderr)
	}

	bootstrap, err := discover(ctx, opts)
	if err != nil {
		return err
	}

	source, err := marketdata.NewClient(
		bootstrap.BaseURL,
		bootstrap.APIKey,
		marketdata.WithPageSize(opts.pageSize),
		marketdata.WithMaxPages(opts.maxPages),
		marketdata.WithHTTPClient(&http.Client{Timeout: opts.requestTimeout}),
	)
	if err != nil {
		return fmt.Errorf("create market data client: %w", err)
	}

	writer := export.NewWriter(opts.format)

	report := func(result crawler.Result) {
		if result.Err != nil {
			writeFormat(stderr, "FAIL %-14s %v\n", result.Variant.Slug(), result.Err)
			return
		}
		writeFormat(stderr, "ok   %-14s %5d rows  %s\n", result.Variant.Slug(), result.Quotes, result.Path)
	}

	engine, err := crawler.New(
		source,
		writer,
		opts.outDir,
		crawler.WithConcurrency(opts.concurrency),
		crawler.WithReporter(report),
	)
	if err != nil {
		return fmt.Errorf("create crawler: %w", err)
	}

	results := engine.Run(ctx, opts.variants)

	var failed, rows int
	for _, result := range results {
		if result.Err != nil {
			failed++
			continue
		}
		rows += result.Quotes
	}

	writeFormat(stdout, "wrote %d/%d files (%d rows) to %s\n", len(results)-failed, len(opts.variants), rows, opts.outDir)

	if len(results) < len(opts.variants) {
		return fmt.Errorf("crawl interrupted after %d of %d variants", len(results), len(opts.variants))
	}
	if failed > 0 {
		if allAccessBlocked(results) {
			writeFormat(stderr, "hint: a API legada do InfoMoney/XP bloqueou este IP; use -dashboard (brapi/Yahoo) para gerar o dashboard.\n")
		}
		return fmt.Errorf("%d of %d variants failed", failed, len(opts.variants))
	}

	return nil
}

func allAccessBlocked(results []crawler.Result) bool {
	if len(results) == 0 {
		return false
	}

	for _, result := range results {
		if result.Err == nil || !errors.Is(result.Err, marketdata.ErrAccessBlocked) {
			return false
		}
	}

	return true
}

func runDashboard(ctx context.Context, opts options, stdout, stderr io.Writer) error {
	client, err := brapi.NewClient(
		brapi.WithBaseURL(opts.brapiBaseURL),
		brapi.WithHTTPClient(&http.Client{Timeout: opts.requestTimeout}),
	)
	if err != nil {
		return fmt.Errorf("create brapi client: %w", err)
	}

	builderOpts := []dashboard.Option{dashboard.WithLimit(opts.dashboardLimit)}
	if opts.smallCaps {
		builderOpts = append(builderOpts, dashboard.WithSmallCaps(dashboard.SmallCapsConfig{}))
	}
	indexOpts := []marketindex.Option{
		marketindex.WithBaseURL(opts.yahooBaseURL),
		marketindex.WithHTTPClient(&http.Client{Timeout: opts.requestTimeout}),
	}

	if !opts.noIndices && opts.indicesFallbackURL != "" {
		fallbackClient := &http.Client{Timeout: 5 * time.Second}
		fallbackQuotes, fallbackErr := marketindex.FetchSnapshotIndices(ctx, fallbackClient, opts.indicesFallbackURL)
		if fallbackErr == nil && len(fallbackQuotes) > 0 {
			indexOpts = append(indexOpts, marketindex.WithFallback(fallbackQuotes))
		} else if fallbackErr != nil {
			writeFormat(stderr, "warn fallback de índices indisponível: %v\n", fallbackErr)
		}
	}

	indexClient, indexErr := marketindex.NewClient(indexOpts...)
	if indexErr != nil {
		return fmt.Errorf("create market index client: %w", indexErr)
	}
	historyFetcher := dashboard.HistoryFetcher(indexClient)
	if strings.TrimSpace(opts.historyFallbackURL) != "" {
		fallbackClient := &http.Client{Timeout: 10 * time.Second}
		fallback := newWorkerHistoryFetcher(opts.historyFallbackURL, fallbackClient)
		historyFetcher = newHistoryFallbackFetcher(indexClient, fallback, stderr)
	}
	builderOpts = append(builderOpts, dashboard.WithHistoryFetcher(historyFetcher))
	if !opts.noIndices {
		builderOpts = append(builderOpts, dashboard.WithIndexFetcher(indexClient))
	}

	builder, err := dashboard.NewBuilder(client, builderOpts...)
	if err != nil {
		return fmt.Errorf("create dashboard builder: %w", err)
	}

	snapshot, err := builder.Build(ctx)
	if err != nil {
		return fmt.Errorf("build dashboard: %w", err)
	}

	if !opts.noCrypto {
		crypto, cryptoErr := indexClient.FetchAll(ctx, marketindex.DefaultCrypto())
		if cryptoErr != nil {
			writeFormat(stderr, "warn cripto indisponível: %v\n", cryptoErr)
		} else {
			snapshot.Crypto = crypto
		}
	}

	path := filepath.Join(opts.outDir, "latest.json")
	if err := dashboard.Write(ctx, path, snapshot); err != nil {
		return fmt.Errorf("write dashboard: %w", err)
	}

	sections := []struct {
		label  string
		groups []dashboard.Group
	}{
		{label: "alta", groups: snapshot.Groups},
		{label: "baixa", groups: snapshot.Lows},
	}

	var failed int
	for _, section := range sections {
		for _, group := range section.groups {
			if group.Error != "" {
				failed++
				writeFormat(stderr, "warn %s %-6s %s\n", section.label, group.Key, group.Error)
				continue
			}
			writeFormat(stderr, "ok   %s %-6s %d items\n", section.label, group.Key, len(group.Items))
		}
	}

	var indexFailures int
	for _, index := range snapshot.Indices {
		if index.Error != "" {
			indexFailures++
			writeFormat(stderr, "warn índice %-8s %s\n", index.Key, index.Error)
		}
	}

	writeFormat(stdout, "wrote %s (%d altas, %d baixas, %d índices, %d grupos com erro, %d índices com erro, %s)\n",
		path, len(snapshot.Groups), len(snapshot.Lows), len(snapshot.Indices), failed, indexFailures,
		snapshot.GeneratedAt.Format(time.RFC3339))

	return nil
}

func discover(ctx context.Context, opts options) (marketdata.Bootstrap, error) {
	if opts.baseURL != "" && opts.apiKey != "" {
		return marketdata.Bootstrap{BaseURL: opts.baseURL, APIKey: opts.apiKey}, nil
	}

	client := &http.Client{Timeout: opts.requestTimeout}

	bootstrap, err := marketdata.Discover(ctx, client, opts.pageURL)
	if err != nil {
		return marketdata.Bootstrap{}, fmt.Errorf("discover API configuration: %w", err)
	}

	if opts.baseURL != "" {
		bootstrap.BaseURL = opts.baseURL
	}
	if opts.apiKey != "" {
		bootstrap.APIKey = opts.apiKey
	}

	return bootstrap, nil
}

func writeLine(w io.Writer, args ...any) {
	_, _ = fmt.Fprintln(w, args...)
}

func writeFormat(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}
