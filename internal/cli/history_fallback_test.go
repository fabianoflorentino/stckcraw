package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fabianoflorentino/stckcraw/internal/marketindex"
)

type stubHistoryFetcher struct {
	histories map[string][]marketindex.HistoryPoint
	err       error
	symbols   []string
}

func (s *stubHistoryFetcher) FetchHistories(_ context.Context, symbols []string) (map[string][]marketindex.HistoryPoint, error) {
	s.symbols = append([]string(nil), symbols...)
	return s.histories, s.err
}

func testHistoryPoints(value float64) []marketindex.HistoryPoint {
	return []marketindex.HistoryPoint{{
		Date:  time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC),
		Close: value,
	}}
}

func TestHistoryFallbackFetcherFillsMissingSymbols(t *testing.T) {
	t.Parallel()

	primaryErr := errors.New("spark 429")
	primary := &stubHistoryFetcher{
		histories: map[string][]marketindex.HistoryPoint{
			"PETR4": testHistoryPoints(10),
		},
		err: primaryErr,
	}
	fallback := &stubHistoryFetcher{
		histories: map[string][]marketindex.HistoryPoint{
			"VALE3": testHistoryPoints(20),
		},
	}
	var log bytes.Buffer

	fetcher := newHistoryFallbackFetcher(primary, fallback, &log)
	got, err := fetcher.FetchHistories(context.Background(), []string{"PETR4", "VALE3"})
	if !errors.Is(err, primaryErr) {
		t.Fatalf("FetchHistories() error = %v, want %v", err, primaryErr)
	}
	if len(got["PETR4"]) != 1 || len(got["VALE3"]) != 1 {
		t.Fatalf("histories = %+v, want both symbols", got)
	}
	if len(fallback.symbols) != 1 || fallback.symbols[0] != "VALE3" {
		t.Errorf("fallback symbols = %v, want [VALE3]", fallback.symbols)
	}
	if !strings.Contains(log.String(), "tentando Worker") {
		t.Errorf("log = %q, want fallback notice", log.String())
	}
}

func TestHistoryFallbackFetcherSkipsFallbackWhenComplete(t *testing.T) {
	t.Parallel()

	primary := &stubHistoryFetcher{
		histories: map[string][]marketindex.HistoryPoint{
			"PETR4": testHistoryPoints(10),
			"VALE3": testHistoryPoints(20),
		},
	}
	fallback := &stubHistoryFetcher{}
	var log bytes.Buffer

	fetcher := newHistoryFallbackFetcher(primary, fallback, &log)
	got, err := fetcher.FetchHistories(context.Background(), []string{"PETR4", "VALE3"})
	if err != nil {
		t.Fatalf("FetchHistories() error = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("histories = %+v, want 2 symbols", got)
	}
	if len(fallback.symbols) != 0 {
		t.Errorf("fallback called with %v, want no call", fallback.symbols)
	}
	if log.Len() != 0 {
		t.Errorf("log = %q, want empty", log.String())
	}
}

func TestWorkerHistoryFetcherFetchesPoints(t *testing.T) {
	t.Parallel()

	var (
		mu   sync.Mutex
		seen = make(map[string]string)
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/history" {
			http.NotFound(w, r)
			return
		}
		symbol := r.URL.Query().Get("symbol")
		mu.Lock()
		seen[symbol] = r.URL.Query().Get("range")
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"points":[{"date":"2026-11-28T00:00:00Z","close":10}]}`)
	}))
	defer server.Close()

	fetcher := newWorkerHistoryFetcher(server.URL+"/history", server.Client())
	got, err := fetcher.FetchHistories(context.Background(), []string{"PETR4", " vale3 "})
	if err != nil {
		t.Fatalf("FetchHistories() error = %v", err)
	}
	if len(got) != 2 || len(got["PETR4"]) != 1 || len(got["VALE3"]) != 1 {
		t.Fatalf("histories = %+v, want PETR4 and VALE3", got)
	}
	if seen["PETR4"] != "1mo" || seen["VALE3"] != "1mo" {
		t.Errorf("seen ranges = %v, want 1mo", seen)
	}
}

func TestWorkerHistoryFetcherRejectsEmptyPoints(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"points": []any{}})
	}))
	defer server.Close()

	fetcher := newWorkerHistoryFetcher(server.URL, server.Client())
	_, err := fetcher.FetchHistories(context.Background(), []string{"PETR4"})
	if err == nil {
		t.Fatal("FetchHistories() error = nil, want error")
	}
}
