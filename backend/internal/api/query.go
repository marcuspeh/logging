package api

import (
	"container/heap"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	parquetgo "github.com/parquet-go/parquet-go"

	"github.com/marcuspeh/logging-backend/internal/model"
	"github.com/marcuspeh/logging-backend/internal/parquet"
)

// Query holds the parsed query parameters (PLAN §6).
//
// Either Project or LogID must be set (enforced by the handler).
type Query struct {
	Project string
	LogID   string
	Level   string
	// Keyword is a free-text expression matched against the log
	// message. See keyword.go for the expression syntax.
	Keyword string
	From    time.Time
	To      time.Time
	Limit   int
	Offset  int
	Order   Order
}

// Order is the result ordering by timestamp.
type Order int

const (
	OrderDesc Order = iota // newest first (default)
	OrderAsc               // oldest first
)

func (o Order) String() string {
	if o == OrderAsc {
		return "asc"
	}
	return "desc"
}

// ResultRow is the JSON shape returned to clients. Caller carries
// the SDK-resolved "file:LINE" of the call site, or "" when caller
// capture is disabled.
type ResultRow struct {
	Timestamp time.Time `json:"timestamp"`
	Project   string    `json:"project"`
	LogID     string    `json:"logid"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	Caller    string    `json:"caller"`
}

// Response is the envelope around a list of ResultRows.
type Response struct {
	Count   int         `json:"count"`
	Results []ResultRow `json:"results"`
}

// TailSource supplies events that have been accepted by the writer but
// not yet sealed into a Parquet file. *parquet.Writer satisfies it.
type TailSource interface {
	Tail() []model.LogEvent
}

// Engine runs queries across an IndexLoader.
type Engine struct {
	loader *IndexLoader
	logger *slog.Logger
	tail   TailSource
}

// NewEngine constructs an Engine bound to a loader. An optional
// TailSource may be supplied so events that are not yet sealed into a
// Parquet file remain queryable. The variadic keeps existing call sites
// (which pass only loader+logger) compiling unchanged.
func NewEngine(loader *IndexLoader, logger *slog.Logger, tail ...TailSource) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	e := &Engine{loader: loader, logger: logger}
	if len(tail) > 0 {
		e.tail = tail[0]
	}
	return e
}

// Execute runs q, returning up to q.Limit rows. Either q.Project or q.LogID
// must be non-empty.
//
// Parquet files that fail to open or read are logged and skipped rather
// than aborting the whole query — a single truncated / mid-rotation file
// shouldn't block every other project from being searchable. After a
// skip we also reload the index in the background so the bad entry is
// dropped from future queries (the writer may not have finished flushing
// it yet).
const maxQueryAttempts = 3

func (e *Engine) Execute(q Query) (Response, error) {
	matcher, err := compileKeyword(q.Keyword)
	if err != nil {
		return Response{Count: 0, Results: []ResultRow{}}, fmt.Errorf("keyword: %w", err)
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	// Keep only as many rows as the requested page can need. Count is
	// still the true total because every match increments the collector.
	keep := offset + limit
	if offset > int(^uint(0)>>1)-limit {
		keep = int(^uint(0) >> 1)
	}

	var collector *rowCollector
	for attempt := 0; attempt < maxQueryAttempts; attempt++ {
		entries := e.loader.Filter(q)
		collector = newRowCollector(q.Order, keep)
		skipped := make([]string, 0)
		retry := false
		for _, ent := range entries {
			// Collect one file at a time so a mid-stream read error discards
			// the whole file instead of leaving partial rows in the result.
			fileRows := newRowCollector(q.Order, keep)
			if err := scanParquetRows(ent.Path, q, matcher, fileRows.add); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					// Compaction or retention removed a file this index
					// snapshot still references. Reload and retry so the
					// query sees the replacement (or drops deleted data)
					// instead of silently losing rows.
					retry = true
					if attempt+1 < maxQueryAttempts {
						break
					}
					e.logger.Debug("parquet file disappeared during query", "path", ent.Path)
					skipped = append(skipped, ent.Path)
					continue
				}
				e.logger.Warn("skipping unreadable parquet file", "path", ent.Path, "err", err)
				skipped = append(skipped, ent.Path)
				continue
			}
			collector.absorb(fileRows)
		}
		if retry && attempt+1 < maxQueryAttempts {
			if err := e.loader.Reload(); err != nil {
				e.logger.Warn("index reload after missing file", "err", err)
			}
			continue
		}
		if len(skipped) > 0 {
			// Refresh the index so the bad entries stop being served. A
			// writer still flushing them will re-add them once the file
			// is valid; the IndexLoader validator catches that case.
			go func() {
				if err := e.loader.Reload(); err != nil {
					e.logger.Warn("index reload after skip", "err", err)
				}
			}()
		}
		break
	}

	// Not-yet-sealed events live only in the writer's tail buffer, so the
	// sealed-file index alone would miss the most recent logs.
	if e.tail != nil {
		for _, r := range e.tail.Tail() {
			if rowMatches(r, q, matcher) {
				collector.add(r)
			}
		}
	}

	page := collector.page(offset, limit)
	resp := Response{Count: collector.count, Results: make([]ResultRow, 0, len(page))}
	for _, ev := range page {
		resp.Results = append(resp.Results, ResultRow{
			Timestamp: ev.Timestamp,
			Project:   ev.Project,
			LogID:     ev.LogID,
			Level:     ev.Level,
			Message:   ev.Message,
			Caller:    ev.Caller,
		})
	}
	return resp, nil
}

// rowCollector counts every matching row but retains only the best
// `keep` (offset+limit) rows according to the requested order. The heap
// root is the worst retained row, so a large result set costs O(keep)
// memory instead of O(matches).
type rowCollector struct {
	order Order
	keep  int
	count int
	rows  []model.LogEvent
}

func newRowCollector(order Order, keep int) *rowCollector {
	if keep < 0 {
		keep = 0
	}
	capHint := keep
	if capHint > 1024 {
		capHint = 1024
	}
	return &rowCollector{order: order, keep: keep, rows: make([]model.LogEvent, 0, capHint)}
}

func (c *rowCollector) add(r model.LogEvent) {
	c.count++
	c.insert(r)
}

// absorb merges another collector built with the same order/keep. Only
// the child's retained rows can belong in the parent's top keep, and
// its full match count is added to the total.
func (c *rowCollector) absorb(other *rowCollector) {
	c.count += other.count
	for _, r := range other.rows {
		c.insert(r)
	}
}

func (c *rowCollector) insert(r model.LogEvent) {
	if c.keep == 0 {
		return
	}
	if len(c.rows) < c.keep {
		heap.Push(c, r)
		return
	}
	if c.better(r, c.rows[0]) {
		c.rows[0] = r
		heap.Fix(c, 0)
	}
}

// better reports whether a belongs before b in the result order.
func (c *rowCollector) better(a, b model.LogEvent) bool {
	if c.order == OrderAsc {
		return a.Timestamp.Before(b.Timestamp)
	}
	return a.Timestamp.After(b.Timestamp)
}

// page sorts the retained rows into result order and slices the page.
func (c *rowCollector) page(offset, limit int) []model.LogEvent {
	sort.Slice(c.rows, func(i, j int) bool { return c.better(c.rows[i], c.rows[j]) })
	if offset > len(c.rows) {
		offset = len(c.rows)
	}
	end := offset + limit
	if end > len(c.rows) {
		end = len(c.rows)
	}
	return c.rows[offset:end]
}

// heap.Interface: root is the worst retained row.
func (c *rowCollector) Len() int           { return len(c.rows) }
func (c *rowCollector) Less(i, j int) bool { return c.better(c.rows[j], c.rows[i]) }
func (c *rowCollector) Swap(i, j int)      { c.rows[i], c.rows[j] = c.rows[j], c.rows[i] }
func (c *rowCollector) Push(x any)         { c.rows = append(c.rows, x.(model.LogEvent)) }
func (c *rowCollector) Pop() any {
	n := len(c.rows)
	r := c.rows[n-1]
	c.rows = c.rows[:n-1]
	return r
}

// scanParquetRows streams rows of a file matching q to emit. It opens
// the file once and prunes row groups using the timestamp column's
// index statistics, so a narrow time window decodes only the row groups
// that can contain matches instead of every row in the file.
func scanParquetRows(path string, q Query, matcher *keywordMatcher, emit func(model.LogEvent)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	pf, err := parquetgo.OpenFile(f, st.Size())
	if err != nil {
		return wrapScanErr(path, err)
	}

	groups := pf.RowGroups()
	selected := make([]parquetgo.RowGroup, 0, len(groups))
	for _, g := range groups {
		if rowGroupOverlaps(g, q) {
			selected = append(selected, g)
		}
	}
	if len(selected) == 0 {
		return nil
	}

	// A RowGroup is not an io.ReaderAt, so read it via the row-group
	// reader rather than parquetgo.Read (which needs ReaderAt+size).
	rr := parquetgo.NewGenericRowGroupReader[model.LogEvent](parquetgo.MultiRowGroup(selected...))
	defer rr.Close()

	total := int(rr.NumRows())
	if total <= 0 {
		return nil
	}
	const chunkRows = 4096
	size := chunkRows
	if total < size {
		size = total
	}
	buf := make([]model.LogEvent, size)
	readRows := 0
	for readRows < total {
		n, rerr := rr.Read(buf)
		for i := 0; i < n; i++ {
			r := buf[i]
			if rowMatches(r, q, matcher) {
				emit(r)
			}
		}
		readRows += n
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return wrapScanErr(path, rerr)
		}
		if n == 0 {
			break
		}
	}
	return nil
}

func wrapScanErr(path string, err error) error {
	if errors.Is(err, io.EOF) || strings.Contains(err.Error(), "magic") {
		return fmt.Errorf("%w: %v", parquet.ErrFileUnreadable, err)
	}
	return fmt.Errorf("read %s: %w", path, err)
}

// rowGroupOverlaps reports whether a row group could hold a row inside
// q's time window, using the timestamp leaf column's index statistics.
// Absent statistics mean "might match", so rows are never wrongly dropped.
func rowGroupOverlaps(g parquetgo.RowGroup, q Query) bool {
	if q.From.IsZero() && q.To.IsZero() {
		return true
	}
	chunks := g.ColumnChunks()
	if len(chunks) == 0 {
		return true
	}
	// Timestamp is the first field of LogEvent, so it is leaf column 0.
	ci, err := chunks[0].ColumnIndex()
	if err != nil || ci == nil || ci.NumPages() == 0 {
		return true
	}
	// LogEvent maps time.Time to parquet Timestamp(Nanosecond), so the
	// physical values are nanoseconds since the Unix epoch. A row group
	// can span multiple pages, so take the bounds across every page.
	var minV, maxV int64
	haveBounds := false
	for i := 0; i < ci.NumPages(); i++ {
		if ci.NullPage(i) {
			continue
		}
		lo, hi := ci.MinValue(i), ci.MaxValue(i)
		if lo.IsNull() || hi.IsNull() {
			return true
		}
		l, h := lo.Int64(), hi.Int64()
		if !haveBounds {
			minV, maxV = l, h
			haveBounds = true
			continue
		}
		if l < minV {
			minV = l
		}
		if h > maxV {
			maxV = h
		}
	}
	if !haveBounds {
		return true
	}
	if !q.From.IsZero() && maxV < q.From.UnixNano() {
		return false
	}
	if !q.To.IsZero() && minV > q.To.UnixNano() {
		return false
	}
	return true
}

// rowMatches applies the per-row filters the index can't fully enforce.
// The index narrows to files that *mention* the project, but a single
// file can still contain rows for other projects, so Project is re-checked
// here.
func rowMatches(r model.LogEvent, q Query, matcher *keywordMatcher) bool {
	if q.Project != "" && r.Project != q.Project {
		return false
	}
	if q.LogID != "" && r.LogID != q.LogID {
		return false
	}
	if q.Level != "" && r.Level != q.Level {
		return false
	}
	if matcher != nil && !matcher.match(r.Message) {
		return false
	}
	if !q.From.IsZero() && r.Timestamp.Before(q.From) {
		return false
	}
	if !q.To.IsZero() && r.Timestamp.After(q.To) {
		return false
	}
	return true
}
