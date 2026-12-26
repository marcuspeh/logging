package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	parquetgo "github.com/parquet-go/parquet-go"

	"github.com/marcuspeh/logging-backend/internal/model"
	"github.com/marcuspeh/logging-backend/internal/parquet"
)

func writeFixture(t *testing.T, dir string, events []model.LogEvent, rotateBytes int64) {
	t.Helper()
	w, err := parquet.New(dir, parquet.FlushOptions{
		RotateBytes: rotateBytes,
		FlushRows:   1024,
		FlushEvery:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("parquet.New: %v", err)
	}
	for _, ev := range events {
		if err := w.Write(ev); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func makeEvent(t time.Time, project, logid, level, message string) model.LogEvent {
	return model.LogEvent{Timestamp: t, Project: project, LogID: logid, Level: level, Message: message}
}

func TestIndexLoaderRoundTrip(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	events := []model.LogEvent{
		makeEvent(base, "billing", "req-1", "INFO", "ok"),
		makeEvent(base.Add(time.Second), "auth", "req-2", "ERROR", "boom"),
	}
	writeFixture(t, dir, events, 1<<20)

	loader, err := NewIndexLoader(dir, nil)
	if err != nil {
		t.Fatalf("NewIndexLoader: %v", err)
	}
	if got := loader.Count(); got != 1 {
		t.Fatalf("Count = %d, want 1", got)
	}
	entries := loader.Entries()
	if len(entries) != 1 {
		t.Fatalf("Entries len = %d, want 1", len(entries))
	}
	if entries[0].Index.RowCount != int64(len(events)) {
		t.Errorf("RowCount = %d, want %d", entries[0].Index.RowCount, len(events))
	}
	if got := entries[0].Index.Projects; len(got) != 2 {
		t.Errorf("Projects = %v, want 2 entries", got)
	}
}

func TestIndexLoaderFiltersByProject(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().UTC()
	writeFixture(t, dir, []model.LogEvent{
		makeEvent(base, "alpha", "x", "INFO", "a1"),
		makeEvent(base, "beta", "x", "INFO", "b1"),
	}, 1<<20)

	loader, _ := NewIndexLoader(dir, nil)
	got := loader.Filter(Query{Project: "alpha"})
	if len(got) != 1 {
		t.Fatalf("expected 1 entry for alpha, got %d", len(got))
	}
	if got := loader.Filter(Query{Project: "missing"}); len(got) != 0 {
		t.Errorf("expected 0 entries for missing project, got %d", len(got))
	}
}

func TestIndexLoaderFiltersByTime(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	writeFixture(t, dir, []model.LogEvent{
		makeEvent(base, "p", "x", "INFO", "jan"),
	}, 1<<20)

	loader, _ := NewIndexLoader(dir, nil)
	all := loader.Entries()
	if len(all) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(all))
	}

	q := Query{
		Project: "p",
		From:    base.Add(30 * 24 * time.Hour),
		To:      base.Add(31 * 24 * time.Hour),
	}
	if got := loader.Filter(q); len(got) != 0 {
		t.Errorf("expected 0 entries for time window after file, got %d", len(got))
	}

	q = Query{Project: "p", To: base.Add(time.Hour)}
	if got := loader.Filter(q); len(got) != 1 {
		t.Errorf("expected 1 entry for overlapping window, got %d", len(got))
	}
}

func TestQueryEndToEnd(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	events := []model.LogEvent{
		makeEvent(base, "billing", "req-1", "INFO", "first"),
		makeEvent(base.Add(time.Minute), "billing", "req-1", "ERROR", "second"),
		makeEvent(base.Add(2*time.Minute), "auth", "req-2", "INFO", "third"),
		makeEvent(base.Add(3*time.Minute), "billing", "req-9", "INFO", "fourth"),
	}
	writeFixture(t, dir, events, 1<<20)

	loader, _ := NewIndexLoader(dir, nil)
	engine := NewEngine(loader, nil)

	resp, err := engine.Execute(Query{Project: "billing"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Count != 3 {
		t.Errorf("count = %d, want 3", resp.Count)
	}
	for _, r := range resp.Results {
		if r.Project != "billing" {
			t.Errorf("unexpected project in result: %q", r.Project)
		}
	}

	resp, err = engine.Execute(Query{LogID: "req-1"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Count != 2 {
		t.Errorf("count = %d, want 2", resp.Count)
	}

	if !resp.Results[0].Timestamp.After(resp.Results[1].Timestamp) {
		t.Errorf("default order is not desc: %v", resp.Results)
	}

	resp, err = engine.Execute(Query{Project: "billing", Limit: 1})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// Count is the total matching rows; Results is the page.
	if resp.Count != 3 {
		t.Errorf("count = %d, want 3 (total matches)", resp.Count)
	}
	if len(resp.Results) != 1 {
		t.Errorf("limit not honoured: results = %d, want 1", len(resp.Results))
	}

	resp, err = engine.Execute(Query{Project: "billing", Order: OrderAsc, Limit: 10})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !resp.Results[0].Timestamp.Before(resp.Results[len(resp.Results)-1].Timestamp) {
		t.Errorf("asc order wrong: %+v", resp.Results)
	}

	// Pagination: total count stays the same across pages, and rows
	// don't overlap or skip when stepping through offset. The fixture
	// has 3 billing events (req-1 INFO, req-1 ERROR, req-9 INFO).
	resp, err = engine.Execute(Query{Project: "billing", Limit: 1, Offset: 0})
	if err != nil {
		t.Fatalf("Execute page 0: %v", err)
	}
	first := resp.Results
	if resp.Count != 3 || len(resp.Results) != 1 {
		t.Fatalf("page 0: count=%d results=%d, want 3/1", resp.Count, len(resp.Results))
	}

	resp, err = engine.Execute(Query{Project: "billing", Limit: 2, Offset: 1})
	if err != nil {
		t.Fatalf("Execute page 1: %v", err)
	}
	if resp.Count != 3 || len(resp.Results) != 2 {
		t.Fatalf("page 1: count=%d results=%d, want 3/2", resp.Count, len(resp.Results))
	}
	for _, r := range resp.Results {
		for _, prev := range first {
			if r.Timestamp == prev.Timestamp {
				t.Errorf("page 1 overlaps page 0: %v", r.Timestamp)
			}
		}
	}

	// Offset past the end returns an empty page with the same count.
	resp, err = engine.Execute(Query{Project: "billing", Limit: 10, Offset: 100})
	if err != nil {
		t.Fatalf("Execute past end: %v", err)
	}
	if resp.Count != 3 || len(resp.Results) != 0 {
		t.Errorf("past-end: count=%d results=%d, want 3/0", resp.Count, len(resp.Results))
	}
}

func TestQueryNoMatches(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, []model.LogEvent{
		makeEvent(time.Now(), "p", "x", "INFO", "m"),
	}, 1<<20)
	loader, _ := NewIndexLoader(dir, nil)
	engine := NewEngine(loader, nil)
	resp, err := engine.Execute(Query{LogID: "no-such-id"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Count != 0 {
		t.Errorf("expected 0, got %d", resp.Count)
	}
	if resp.Results == nil {
		t.Error("expected non-nil empty Results slice")
	}
}

// TestQuerySkipsCorruptParquet ensures a truncated parquet file in the
// index does not fail the whole query. This is the regression test for
// the "EOF reading magic header" error users saw when the collector was
// killed mid-rotation: the writer leaves a partial file with a sidecar,
// and the query engine must skip it instead of returning 500.
func TestQuerySkipsCorruptParquet(t *testing.T) {
	dir := t.TempDir()

	// One good file with a real project entry.
	base := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	writeFixture(t, dir, []model.LogEvent{
		makeEvent(base, "billing", "req-1", "INFO", "ok"),
	}, 1<<20)

	// Plant a corrupt sidecar + zero-byte parquet file. Reload() will
	// reject it via parquet.Validate, so the loader never sees it.
	corruptBase := "logs-corrupt-test.parquet"
	if err := os.WriteFile(filepath.Join(dir, corruptBase+".idx.json"), []byte(`{"file":"logs-corrupt-test.parquet","started":"2026-09-06T12:00:00Z","ended":"2026-09-06T12:00:00Z","row_count":0,"projects":["billing"],"size_bytes":0}`), 0o644); err != nil {
		t.Fatalf("write corrupt sidecar: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, corruptBase), []byte("not a parquet file"), 0o644); err != nil {
		t.Fatalf("write corrupt parquet: %v", err)
	}

	loader, _ := NewIndexLoader(dir, nil)
	if n := loader.Count(); n != 1 {
		t.Fatalf("expected loader to skip the corrupt entry, got count=%d", n)
	}

	engine := NewEngine(loader, nil)
	resp, err := engine.Execute(Query{Project: "billing"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Count != 1 {
		t.Errorf("expected 1 result from the good file, got %d", resp.Count)
	}
}

// TestKeywordExpression pins the keyword expression semantics: implicit
// AND between adjacent terms, OR for alternatives, AND binding tighter
// than OR, quoted phrases taken literally, and case-insensitive matching.
func TestKeywordExpression(t *testing.T) {
	tests := []struct {
		name    string
		keyword string
		message string
		want    bool
	}{
		{"single term hits", "timeout", "upstream timeout", true},
		{"single term misses", "timeout", "all good", false},
		{"case insensitive", "TIMEOUT", "upstream Timeout", true},
		{"implicit and", "payment timeout", "payment gateway timeout", true},
		{"implicit and missing a term", "payment timeout", "payment failed", false},
		{"explicit and", "payment AND timeout", "payment gateway timeout", true},
		{"or takes either branch", "payment OR gateway", "gateway retry", true},
		{"or misses both branches", "payment OR gateway", "completely unrelated", false},
		{"and binds tighter than or", "alpha OR beta AND gamma", "alpha beta", true},
		{"and binds tighter than or, second branch", "alpha OR beta AND gamma", "gamma", false},
		{"quoted phrase must be contiguous", `"payment timeout"`, "payment gateway timeout", false},
		{"quoted phrase hits", `"payment timeout"`, "payment timeout occurred", true},
		{"quoted operator is a literal term", `"or"`, "the word or appears", true},
		{"quoted phrase ignores operators", `"a and b"`, "a and b", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := compileKeyword(tc.keyword)
			if err != nil {
				t.Fatalf("compileKeyword(%q): %v", tc.keyword, err)
			}
			if got := m.match(tc.message); got != tc.want {
				t.Errorf("match(%q, %q) = %v, want %v", tc.keyword, tc.message, got, tc.want)
			}
		})
	}
}

func TestKeywordExpressionErrors(t *testing.T) {
	for _, kw := range []string{`"unterminated`, "OR", "AND", `""`} {
		if _, err := compileKeyword(kw); err == nil {
			t.Errorf("compileKeyword(%q) = nil error, want error", kw)
		}
	}

	// An empty expression is not an error — it just means "no filter".
	m, err := compileKeyword("")
	if err != nil {
		t.Fatalf("compileKeyword(\"\"): %v", err)
	}
	if m != nil {
		t.Errorf("compileKeyword(\"\") = %v, want nil matcher", m)
	}
}

func TestQueryKeyword(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	events := []model.LogEvent{
		makeEvent(base, "billing", "req-1", "INFO", "charge succeeded amount=99.00"),
		makeEvent(base.Add(time.Minute), "billing", "req-2", "ERROR", "payment timeout while charging"),
		makeEvent(base.Add(2*time.Minute), "billing", "req-3", "WARN", "gateway retry scheduled"),
		makeEvent(base.Add(3*time.Minute), "auth", "req-4", "INFO", "payment accepted"),
	}
	writeFixture(t, dir, events, 1<<20)

	loader, _ := NewIndexLoader(dir, nil)
	engine := NewEngine(loader, nil)

	tests := []struct {
		name    string
		keyword string
		want    int
	}{
		{"single term", "charge", 1},
		{"no match", "nonexistent", 0},
		{"case insensitive", "PAYMENT", 1},
		{"implicit and", "payment timeout", 1},
		{"or", "payment OR gateway", 2},
		{"quoted phrase", `"payment timeout"`, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := engine.Execute(Query{Project: "billing", Keyword: tc.keyword})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if resp.Count != tc.want {
				t.Errorf("count = %d, want %d (results %+v)", resp.Count, tc.want, resp.Results)
			}
			for _, r := range resp.Results {
				if r.Project != "billing" {
					t.Errorf("unexpected project in result: %q", r.Project)
				}
			}
		})
	}

	// The keyword narrows within the project rather than replacing it:
	// "payment" matches a row in the auth project too, but a
	// billing-scoped query must not return it.
	resp, err := engine.Execute(Query{Project: "billing", Keyword: "payment"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Count != 1 {
		t.Errorf("count = %d, want 1 (billing only)", resp.Count)
	}
	if resp.Results[0].Message != "payment timeout while charging" {
		t.Errorf("unexpected result: %q", resp.Results[0].Message)
	}
}

// fakeTail is a TailSource that returns a fixed set of not-yet-sealed
// events.
type fakeTail struct{ events []model.LogEvent }

func (f *fakeTail) Tail() []model.LogEvent { return f.events }

func TestQueryKeywordMatchesTail(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	writeFixture(t, dir, []model.LogEvent{
		makeEvent(base, "billing", "req-1", "INFO", "sealed charge"),
	}, 1<<20)

	loader, _ := NewIndexLoader(dir, nil)
	tail := &fakeTail{events: []model.LogEvent{
		makeEvent(base.Add(time.Minute), "billing", "req-2", "INFO", "pending charge"),
		makeEvent(base.Add(2*time.Minute), "billing", "req-3", "INFO", "pending refund"),
	}}
	engine := NewEngine(loader, nil, tail)

	// The keyword filters the tail as well as the sealed file: only the
	// "pending charge" row matches "pending charge", not the refund.
	resp, err := engine.Execute(Query{Project: "billing", Keyword: "pending charge"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Count != 1 {
		t.Fatalf("count = %d, want 1 (only the pending charge)", resp.Count)
	}
	if resp.Results[0].Message != "pending charge" {
		t.Errorf("unexpected result: %q", resp.Results[0].Message)
	}
}

func TestHTTPKeywordQuery(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 9, 6, 8, 0, 0, 0, time.UTC)
	writeFixture(t, dir, []model.LogEvent{
		makeEvent(base, "billing", "req-1", "INFO", "charge succeeded"),
		makeEvent(base.Add(time.Minute), "billing", "req-2", "ERROR", "payment timeout"),
	}, 1<<20)
	loader, _ := NewIndexLoader(dir, nil)
	srv := NewServer(loader, nil, nil)
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	// A keyword narrows the results.
	resp, err := http.Get(ts.URL + "/query?project=billing&q=" + url.QueryEscape("payment"))
	if err != nil {
		t.Fatalf("GET /query: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var got Response
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Count != 1 || got.Results[0].Message != "payment timeout" {
		t.Errorf("unexpected response: %+v", got)
	}

	// A keyword alone is not enough — project (or logid) is still required.
	resp2, err := http.Get(ts.URL + "/query?q=" + url.QueryEscape("payment"))
	if err != nil {
		t.Fatalf("GET /query: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 400 {
		t.Errorf("keyword-only status = %d, want 400", resp2.StatusCode)
	}

	// A malformed keyword is a client error, not a 500.
	resp3, err := http.Get(ts.URL + "/query?project=billing&q=" + url.QueryEscape(`"unterminated`))
	if err != nil {
		t.Fatalf("GET /query: %v", err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != 400 {
		t.Errorf("malformed keyword status = %d, want 400", resp3.StatusCode)
	}
}

func TestHTTPHandlers(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 9, 6, 8, 0, 0, 0, time.UTC)
	writeFixture(t, dir, []model.LogEvent{
		makeEvent(base, "billing", "req-1", "INFO", "ok"),
	}, 1<<20)
	loader, _ := NewIndexLoader(dir, nil)
	srv := NewServer(loader, projectsFromJSON(`["algo01-corner2rsi"]`), nil)
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("healthz status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	resp, err = http.Get(ts.URL + "/query")
	if err != nil {
		t.Fatalf("GET /query: %v", err)
	}
	if resp.StatusCode != 400 {
		t.Errorf("missing-param status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	resp, err = http.Get(ts.URL + "/query?project=billing")
	if err != nil {
		t.Fatalf("GET /query?project=billing: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("query status = %d, want 200", resp.StatusCode)
	}
	defer resp.Body.Close()
	var got Response
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Count != 1 || got.Results[0].Project != "billing" {
		t.Errorf("unexpected response: %+v", got)
	}

	resp, err = http.Get(ts.URL + "/files")
	if err != nil {
		t.Fatalf("GET /files: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("files status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	resp, err = http.Get(ts.URL + "/projects")
	if err != nil {
		t.Fatalf("GET /projects: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("projects status = %d, want 200", resp.StatusCode)
	}
	defer resp.Body.Close()
	var projects []string
	if err := json.NewDecoder(resp.Body).Decode(&projects); err != nil {
		t.Fatalf("decode projects: %v", err)
	}
	if len(projects) != 1 || projects[0] != "algo01-corner2rsi" {
		t.Errorf("projects = %v, want [algo01-corner2rsi]", projects)
	}
}

func TestHTTPHealthzViaRun(t *testing.T) {
	dir := t.TempDir()
	loader, _ := NewIndexLoader(dir, nil)
	srv := NewServer(loader, nil, nil)

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

// TestRunGracefulShutdown verifies that Run() unblocks when the context is
// cancelled and the listener is torn down.
func TestRunGracefulShutdown(t *testing.T) {
	dir := t.TempDir()
	loader, _ := NewIndexLoader(dir, nil)
	srv := NewServer(loader, nil, nil)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Run(ctx, addr, time.Second) }()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("Run returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

// TestRowGroupOverlapsChecksAllPages writes one row group spanning
// multiple timestamp pages and verifies pruning uses the bounds across
// every page, not just page 0. Regression for time-bounded queries
// silently dropping rows on page 1+.
func TestRowGroupOverlapsChecksAllPages(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pages.parquet")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	pw := parquetgo.NewGenericWriter[model.LogEvent](f,
		parquetgo.PageBufferSize(64),
		parquetgo.MaxRowsPerRowGroup(1<<20),
	)
	base := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	rows := make([]model.LogEvent, 400)
	for i := range rows {
		ts := base.Add(time.Duration(i) * time.Minute)
		if i >= 200 {
			ts = base.Add(10*time.Hour + time.Duration(i)*time.Minute)
		}
		rows[i] = makeEvent(ts, "p", "l", "INFO", "m")
	}
	if _, err := pw.Write(rows); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := pw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file Close: %v", err)
	}

	rf, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rf.Close()
	st, err := rf.Stat()
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	pf, err := parquetgo.OpenFile(rf, st.Size())
	if err != nil {
		t.Fatalf("parquet OpenFile: %v", err)
	}
	groups := pf.RowGroups()
	if len(groups) != 1 {
		t.Fatalf("row groups = %d, want 1", len(groups))
	}
	ci, err := groups[0].ColumnChunks()[0].ColumnIndex()
	if err != nil || ci == nil || ci.NumPages() <= 1 {
		t.Fatalf("expected multi-page timestamp column index, got ci=%v err=%v", ci, err)
	}

	// Window lies after page 0's last timestamp (base+199m) but within
	// page 1's timestamps, so the row group must not be pruned.
	q := Query{From: base.Add(11 * time.Hour)}
	if !rowGroupOverlaps(groups[0], q) {
		t.Errorf("rowGroupOverlaps pruned a row group whose later pages overlap %v", q.From)
	}
	// A window entirely before the group still prunes it.
	q = Query{To: base.Add(-time.Hour)}
	if rowGroupOverlaps(groups[0], q) {
		t.Errorf("rowGroupOverlaps kept a row group entirely after the query window")
	}
}

func TestRowCollectorBoundsMemoryAndOrdersPage(t *testing.T) {
	base := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	for _, order := range []Order{OrderAsc, OrderDesc} {
		t.Run(order.String(), func(t *testing.T) {
			const total = 100
			c := newRowCollector(order, 3)
			for i := 0; i < total; i++ {
				c.add(makeEvent(base.Add(time.Duration(i)*time.Second), "p", "l", "INFO", "m"))
			}
			if c.count != total {
				t.Fatalf("count = %d, want %d", c.count, total)
			}
			if len(c.rows) != 3 {
				t.Fatalf("retained rows = %d, want 3", len(c.rows))
			}
			page := c.page(0, 3)
			if len(page) != 3 {
				t.Fatalf("page length = %d, want 3", len(page))
			}
			if order == OrderAsc {
				if !page[0].Timestamp.Equal(base) || !page[2].Timestamp.Equal(base.Add(2*time.Second)) {
					t.Errorf("asc page timestamps wrong: %v..%v", page[0].Timestamp, page[2].Timestamp)
				}
			} else {
				want0 := base.Add((total - 1) * time.Second)
				want2 := base.Add((total - 3) * time.Second)
				if !page[0].Timestamp.Equal(want0) || !page[2].Timestamp.Equal(want2) {
					t.Errorf("desc page timestamps wrong: %v..%v, want %v..%v",
						page[0].Timestamp, page[2].Timestamp, want0, want2)
				}
			}
		})
	}
}

func TestQueryLargeResultStreamsAllRows(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	const n = 5000
	events := make([]model.LogEvent, n)
	for i := range events {
		events[i] = makeEvent(base.Add(time.Duration(i)*time.Second), "p", "l", "INFO", "m")
	}
	writeFixture(t, dir, events, 1<<20)

	loader, _ := NewIndexLoader(dir, nil)
	engine := NewEngine(loader, nil)
	resp, err := engine.Execute(Query{Project: "p", Limit: 10})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Count != n {
		t.Errorf("count = %d, want %d", resp.Count, n)
	}
	if len(resp.Results) != 10 {
		t.Errorf("results = %d, want 10", len(resp.Results))
	}
	if !resp.Results[0].Timestamp.Equal(base.Add((n - 1) * time.Second)) {
		t.Errorf("first result timestamp = %v, want newest", resp.Results[0].Timestamp)
	}
}

// TestQueryRetriesAfterCompactionDeletesSource simulates a compaction
// that replaced two indexed source files with one merged file while the
// engine held the old index snapshot. The query must reload and return
// all rows instead of losing the deleted sources.
func TestQueryRetriesAfterCompactionDeletesSource(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	ev1 := makeEvent(base, "p", "l", "INFO", "one")
	ev2 := makeEvent(base.Add(time.Minute), "p", "l", "INFO", "two")
	ev3 := makeEvent(base.Add(2*time.Minute), "p", "l", "INFO", "three")
	writeFixture(t, dir, []model.LogEvent{ev1}, 1<<20)
	writeFixture(t, dir, []model.LogEvent{ev2}, 1<<20)

	loader, err := NewIndexLoader(dir, nil)
	if err != nil {
		t.Fatalf("NewIndexLoader: %v", err)
	}
	oldEntries := loader.Entries()
	if len(oldEntries) != 2 {
		t.Fatalf("entries = %d, want 2", len(oldEntries))
	}

	// Merged replacement file containing all three rows.
	writeFixture(t, dir, []model.LogEvent{ev1, ev2, ev3}, 1<<20)
	// Remove the source files + sidecars the old snapshot references.
	for _, ent := range oldEntries {
		for _, p := range []string{ent.Path, ent.Path + ".idx.json"} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				t.Fatalf("remove %s: %v", p, err)
			}
		}
	}

	engine := NewEngine(loader, nil)
	resp, err := engine.Execute(Query{Project: "p"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if resp.Count != 3 {
		t.Errorf("count = %d, want 3 after retry over merged file", resp.Count)
	}
}

// TestIndexLoaderThrottlesUnreadableWarn verifies that a sidecar whose
// parquet file is missing (or otherwise unreadable) only logs a WARN
// once per unreadableWarnInterval, not on every periodic Reload().
//
// Regression for an incident where a single orphan sidecar produced one
// WARN every indexReloadInterval (30s) → several thousand noise lines
// per day in the collector log.
func TestIndexLoaderThrottlesUnreadableWarn(t *testing.T) {
	dir := t.TempDir()

	// Plant a sidecar with no matching parquet file.
	const orphan = "logs-orphan.parquet"
	sidecar := []byte(`{"file":"logs-orphan.parquet","started":"2026-09-06T12:00:00Z","ended":"2026-09-06T12:00:00Z","row_count":1,"projects":["x"],"size_bytes":100}`)
	if err := os.WriteFile(filepath.Join(dir, orphan+".idx.json"), sidecar, 0o644); err != nil {
		t.Fatalf("write sidecar: %v", err)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	l := &IndexLoader{
		dir:                    dir,
		logger:                 logger,
		lastUnreadableWarn:     make(map[string]time.Time),
		unreadableWarnInterval: 1 * time.Hour,
	}
	if err := l.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	// Run 50 more reloads — they must NOT produce additional WARN lines.
	for i := 0; i < 50; i++ {
		if err := l.Reload(); err != nil {
			t.Fatalf("Reload %d: %v", i, err)
		}
	}

	warns := bytes.Count(logBuf.Bytes(), []byte(`"skipping unreadable parquet file"`))
	if warns != 1 {
		t.Fatalf("expected exactly 1 WARN across 51 reloads, got %d\nlogs:\n%s", warns, logBuf.String())
	}
}

// TestIndexLoaderReloadsAfterOrphanFixed ensures the throttle clears
// once the orphan is repaired, so the operator gets a fresh WARN if it
// breaks again.
func TestIndexLoaderReloadsAfterOrphanFixed(t *testing.T) {
	dir := t.TempDir()

	const base = "logs-throttle.parquet"
	sidecar := []byte(`{"file":"logs-throttle.parquet","started":"2026-09-06T12:00:00Z","ended":"2026-09-06T12:00:00Z","row_count":1,"projects":["x"],"size_bytes":100}`)
	if err := os.WriteFile(filepath.Join(dir, base+".idx.json"), sidecar, 0o644); err != nil {
		t.Fatalf("write sidecar: %v", err)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	l := &IndexLoader{
		dir:                    dir,
		logger:                 logger,
		lastUnreadableWarn:     make(map[string]time.Time),
		unreadableWarnInterval: 1 * time.Hour,
	}

	// 1) Missing parquet → 1 WARN, throttle armed.
	if err := l.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if w := bytes.Count(logBuf.Bytes(), []byte(`"skipping unreadable parquet file"`)); w != 1 {
		t.Fatalf("step 1: warns = %d, want 1", w)
	}

	// 2) Drop the orphan sidecar (operator cleaned it up) → no new
	//    WARN, throttle entry pruned.
	if err := os.Remove(filepath.Join(dir, base+".idx.json")); err != nil {
		t.Fatalf("remove sidecar: %v", err)
	}
	if err := l.Reload(); err != nil {
		t.Fatalf("Reload after cleanup: %v", err)
	}
	if w := bytes.Count(logBuf.Bytes(), []byte(`"skipping unreadable parquet file"`)); w != 1 {
		t.Fatalf("step 2: warns = %d, want still 1", w)
	}

	// 3) Re-introduce the orphan (operator restored a stale sidecar
	//    from a backup, say) → fresh WARN, since the previous throttle
	//    entry was pruned in step 2.
	if err := os.WriteFile(filepath.Join(dir, base+".idx.json"), sidecar, 0o644); err != nil {
		t.Fatalf("re-write sidecar: %v", err)
	}
	if err := l.Reload(); err != nil {
		t.Fatalf("Reload after rebreak: %v", err)
	}
	if w := bytes.Count(logBuf.Bytes(), []byte(`"skipping unreadable parquet file"`)); w != 2 {
		t.Fatalf("step 3: warns = %d, want 2 (throttle should have cleared)", w)
	}
}
