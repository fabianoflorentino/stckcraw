package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/fabianoflorentino/stckcraw/internal/dashboard"
	"github.com/fabianoflorentino/stckcraw/internal/marketindex"
)

const historyFallbackConcurrency = 4

// historyFallbackFetcher keeps the primary history source but fills missing
// symbols from a fallback source.
type historyFallbackFetcher struct {
	primary  dashboard.HistoryFetcher
	fallback dashboard.HistoryFetcher
	log      io.Writer
}

func newHistoryFallbackFetcher(primary, fallback dashboard.HistoryFetcher, log io.Writer) *historyFallbackFetcher {
	if log == nil {
		log = io.Discard
	}

	return &historyFallbackFetcher{
		primary:  primary,
		fallback: fallback,
		log:      log,
	}
}

// FetchHistories fetches histories from the primary source and retries only
// the missing symbols against the fallback source.
func (f *historyFallbackFetcher) FetchHistories(ctx context.Context, symbols []string) (map[string][]marketindex.HistoryPoint, error) {
	histories, primaryErr := f.primary.FetchHistories(ctx, symbols)
	if histories == nil {
		histories = make(map[string][]marketindex.HistoryPoint, len(symbols))
	}

	missing := make([]string, 0, len(symbols))
	for _, symbol := range symbols {
		if len(histories[symbol]) == 0 {
			missing = append(missing, symbol)
		}
	}
	if len(missing) == 0 {
		return histories, primaryErr
	}

	writeFormat(f.log, "warn histórico via Yahoo incompleto (%d/%d); tentando Worker\n", len(missing), len(symbols))
	fallbackHistories, fallbackErr := f.fallback.FetchHistories(ctx, missing)
	for symbol, points := range fallbackHistories {
		if len(points) > 0 {
			histories[symbol] = points
		}
	}

	if fallbackErr != nil {
		writeFormat(f.log, "warn fallback de histórico incompleto: %v\n", fallbackErr)
	} else {
		writeFormat(f.log, "warn histórico recuperado via Worker para %d símbolo(s)\n", len(fallbackHistories))
	}

	return histories, errors.Join(primaryErr, fallbackErr)
}

// workerHistoryFetcher fetches one-month histories from the Cloudflare Worker.
type workerHistoryFetcher struct {
	baseURL     string
	client      *http.Client
	concurrency int
}

func newWorkerHistoryFetcher(baseURL string, client *http.Client) *workerHistoryFetcher {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}

	return &workerHistoryFetcher{
		baseURL:     strings.TrimRight(baseURL, "/"),
		client:      client,
		concurrency: historyFallbackConcurrency,
	}
}

// FetchHistories fetches histories for all symbols with bounded concurrency.
func (f *workerHistoryFetcher) FetchHistories(ctx context.Context, symbols []string) (map[string][]marketindex.HistoryPoint, error) {
	histories := make(map[string][]marketindex.HistoryPoint, len(symbols))
	concurrency := f.concurrency
	if concurrency < 1 {
		concurrency = 1
	}

	var (
		mu       sync.Mutex
		failures []error
		wg       sync.WaitGroup
		sem      = make(chan struct{}, concurrency)
	)

	for _, rawSymbol := range symbols {
		symbol := strings.ToUpper(strings.TrimSpace(rawSymbol))
		if symbol == "" {
			continue
		}

		wg.Add(1)
		go func() {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			points, err := f.fetch(ctx, symbol)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", symbol, err))
				return
			}
			histories[symbol] = points
		}()
	}

	wg.Wait()
	if err := ctx.Err(); err != nil {
		return histories, err
	}

	return histories, errors.Join(failures...)
}

func (f *workerHistoryFetcher) fetch(ctx context.Context, symbol string) ([]marketindex.HistoryPoint, error) {
	target, err := url.Parse(f.baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse history fallback URL: %w", err)
	}
	query := target.Query()
	query.Set("symbol", symbol)
	query.Set("range", "1mo")
	target.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build history fallback request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "stckcraw-history-fallback")

	response, err := f.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("do history fallback request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<10))
		if readErr != nil {
			return nil, fmt.Errorf("history fallback status %d (read body: %w)", response.StatusCode, readErr)
		}
		return nil, fmt.Errorf("history fallback status %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}

	var payload struct {
		Points []marketindex.HistoryPoint `json:"points"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode history fallback response: %w", err)
	}
	if len(payload.Points) == 0 {
		return nil, errors.New("history fallback returned no points")
	}

	return payload.Points, nil
}
