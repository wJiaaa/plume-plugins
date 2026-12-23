package symbols

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedSampleWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	files := map[string]string{
		"go.mod":                 "module example.com/demo\n",
		"internal/auth/token.go": "package auth\ntype TokenStore struct{}\nfunc (s *TokenStore) RefreshAccessToken() error { return nil }\n",
		"web/app.ts":             "export function renderWorkspaceBanner() { return 'ok' }\n",
		"node_modules/x/a.js":    "export function shouldBeSkipped() {}\n",
	}
	for rel, body := range files {
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func TestIndexerDiskSnapshotSurvivesColdRestartAndExpiresTTL(t *testing.T) {
	ws := seedSampleWorkspace(t)
	cacheDir := t.TempDir()

	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	clk := func() time.Time { return now }

	ix1 := NewIndexer(IndexerOptions{
		CacheTTL: 10 * time.Minute,
		Clock:    clk,
		CacheDir: cacheDir,
	})
	idx1, err := ix1.GetOrBuild(context.Background(), ws)
	if err != nil {
		t.Fatalf("initial build failed: %v", err)
	}
	if idx1.Stats.CacheHit || idx1.Stats.SymbolCount < 3 {
		t.Fatalf("unexpected initial stats: %+v", idx1.Stats)
	}

	// Simulate onDemand process restart with a brand-new Indexer sharing the same disk cache directory.
	var rescans atomic.Int32
	ix2 := NewIndexer(IndexerOptions{
		CacheTTL: 10 * time.Minute,
		Clock:    clk,
		CacheDir: cacheDir,
	})
	ix2.scanHook = func(context.Context, string) { rescans.Add(1) }

	st, ok := ix2.Stats(ws)
	if !ok || !st.CacheHit || st.SymbolCount != idx1.Stats.SymbolCount {
		t.Fatalf("expected warm disk snapshot stats on restarted indexer, ok=%v st=%+v", ok, st)
	}
	idx2, err := ix2.GetOrBuild(context.Background(), ws)
	if err != nil {
		t.Fatalf("warm GetOrBuild failed: %v", err)
	}
	if !idx2.Stats.CacheHit || rescans.Load() != 0 {
		t.Fatalf("expected disk cache hit without rescan: hit=%v rescans=%d", idx2.Stats.CacheHit, rescans.Load())
	}

	// Advance past TTL: both memory and disk cache must expire and trigger a fresh scan.
	now = now.Add(11 * time.Minute)
	if _, ok := ix2.Stats(ws); ok {
		t.Fatal("expected expired snapshot to report ok=false")
	}
	idx3, err := ix2.GetOrBuild(context.Background(), ws)
	if err != nil {
		t.Fatalf("post-TTL GetOrBuild failed: %v", err)
	}
	if idx3.Stats.CacheHit || rescans.Load() != 1 {
		t.Fatalf("expected fresh scan after TTL expiry: hit=%v rescans=%d", idx3.Stats.CacheHit, rescans.Load())
	}
}

func TestIndexerSingleflightCoalescingAndTruncationCap(t *testing.T) {
	ws := seedSampleWorkspace(t)
	var scans atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 1)

	ix := NewIndexer(IndexerOptions{MaxSymbols: 2})
	ix.scanHook = func(context.Context, string) {
		scans.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-gate
	}

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			idx, err := ix.GetOrBuild(context.Background(), ws)
			if err != nil {
				errs <- err
				return
			}
			if !idx.Stats.Truncated || len(idx.Symbols) != 2 {
				errs <- os.ErrInvalid
			}
		}()
	}

	<-started
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("coalesced build error: %v", err)
	}
	if scans.Load() != 1 {
		t.Fatalf("expected exactly 1 coalesced scan, got %d", scans.Load())
	}
}

func TestSearchRankingAndInteractiveMinLength(t *testing.T) {
	idx := &WorkspaceIndex{
		Root: "/ws",
		Symbols: []Symbol{
			{Name: "RefreshAccessToken", Kind: KindMethod, Language: "go", File: "a.go", Line: 10},
			{Name: "refresh", Kind: KindFunc, Language: "go", File: "b.go", Line: 2},
			{Name: "rat", Kind: KindFunc, Language: "go", File: "c.go", Line: 1},
		},
		Stats: IndexStats{FileCount: 3, SymbolCount: 3},
	}

	if _, err := Search(idx, QueryOptions{Query: "a", Interactive: true}); err != ErrQueryTooShort {
		t.Fatalf("expected ErrQueryTooShort, got %v", err)
	}

	res, err := Search(idx, QueryOptions{Query: "rat", Interactive: true})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if len(res.Hits) < 2 || res.Hits[0].Symbol.Name != "rat" || res.Hits[1].Symbol.Name != "RefreshAccessToken" {
		t.Fatalf("unexpected ranking order: %+v", res.Hits)
	}
}

func TestIndexerDiskBackedZeroResidentAndSelfHealsMissingIdx(t *testing.T) {
	ws := seedSampleWorkspace(t)
	cacheDir := t.TempDir()

	// Seed a legacy v1 JSON snapshot that should be pruned once v2 writes.
	legacyFile := filepath.Join(cacheDir, "deadbeef0123456789abcdef.json")
	if err := os.WriteFile(legacyFile, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var scans atomic.Int32
	ix := NewIndexer(IndexerOptions{CacheDir: cacheDir})
	ix.scanHook = func(context.Context, string) { scans.Add(1) }

	st, err := ix.RebuildStats(context.Background(), ws)
	if err != nil {
		t.Fatalf("RebuildStats failed: %v", err)
	}
	if st.SymbolCount < 3 || scans.Load() != 1 {
		t.Fatalf("unexpected rebuild stats=%+v scans=%d", st, scans.Load())
	}
	if len(ix.mem) != 0 {
		t.Fatalf("disk-backed indexer must not retain symbols in memory map, got %d entries", len(ix.mem))
	}
	if _, err := os.Stat(legacyFile); !os.IsNotExist(err) {
		t.Fatalf("expected legacy v1 snapshot pruned, stat err=%v", err)
	}

	// Streaming search hits disk directly with zero rescan.
	res, err := QueryWorkspace(context.Background(), ix, ws, QueryOptions{
		Query:       "rat",
		Language:    "go",
		PathPrefix:  "internal/auth/",
		Interactive: true,
	})
	if err != nil {
		t.Fatalf("QueryWorkspace failed: %v", err)
	}
	if !res.Stats.CacheHit || scans.Load() != 1 || len(res.Hits) != 1 || res.Hits[0].Symbol.Name != "RefreshAccessToken" {
		t.Fatalf("unexpected disk search result: hits=%+v stats=%+v scans=%d", res.Hits, res.Stats, scans.Load())
	}

	// Removing .idx makes Stats report miss and QueryWorkspace self-heal with a fresh scan.
	key, err := normalizeWorkspaceRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	_, idxPath := ix.diskPaths(key)
	if err := os.Remove(idxPath); err != nil {
		t.Fatal(err)
	}
	if _, ok := ix.Stats(ws); ok {
		t.Fatal("Stats must report ok=false when .idx file is missing")
	}
	healed, err := QueryWorkspace(context.Background(), ix, ws, QueryOptions{Query: "renderWorkspace", Interactive: true})
	if err != nil {
		t.Fatalf("self-heal QueryWorkspace failed: %v", err)
	}
	if scans.Load() != 2 || len(healed.Hits) != 1 || healed.Hits[0].Symbol.Name != "renderWorkspaceBanner" {
		t.Fatalf("expected self-heal rebuild: scans=%d hits=%+v", scans.Load(), healed.Hits)
	}
}

func TestScoreSymbolMatchBytesParity(t *testing.T) {
	cases := []struct {
		name  string
		query string
		exact bool
	}{
		{"RefreshAccessToken", "RefreshAccessToken", false},
		{"RefreshAccessToken", "refreshaccesstoken", false},
		{"RefreshAccessToken", "refreshaccesstoken", true},
		{"RefreshAccessToken", "Refresh", false},
		{"RefreshAccessToken", "Refresh", true},
		{"RefreshAccessToken", "rat", false},
		{"snake_case_symbol", "scs", false},
		{"RefreshAccessToken", "Access", false},
		{"RefreshAccessToken", "rftkn", false},
		{"RefreshAccessToken", "zzz", false},
		{"符号索引函数", "索引", false},
		{"handle符号RPC", "符号", false},
	}
	for _, tc := range cases {
		wantRank, wantOK := scoreSymbolMatch(tc.name, tc.query, tc.exact)
		gotRank, gotOK := scoreSymbolMatchBytes([]byte(tc.name), tc.query, strings.ToLower(tc.query), tc.exact)
		if gotRank != wantRank || gotOK != wantOK {
			t.Fatalf("parity mismatch for (%q, %q, exact=%v): got=(%d,%v) want=(%d,%v)",
				tc.name, tc.query, tc.exact, gotRank, gotOK, wantRank, wantOK)
		}
	}
}
