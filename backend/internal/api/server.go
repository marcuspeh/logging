package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/marcuspeh/logging-backend/internal/configstore"
)

// Server is the HTTP front-end for queries.
type Server struct {
	loader   *IndexLoader
	engine   *Engine
	projects *configstore.ProjectsProvider
	logger   *slog.Logger
}

// NewServer wires the HTTP routes against the given loader. The
// projects provider may be nil — handleProjects will then 503. An
// optional TailSource may be supplied so events that are not yet sealed
// into a Parquet file are still queryable. The variadic keeps existing
// call sites (which pass only loader+projects+logger) compiling.
func NewServer(loader *IndexLoader, projects *configstore.ProjectsProvider, logger *slog.Logger, tail ...TailSource) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		loader:   loader,
		engine:   NewEngine(loader, logger, tail...),
		projects: projects,
		logger:   logger,
	}
}

// Router returns the configured HTTP handler.
func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", s.handleHealth)
	r.Get("/query", s.handleQuery)
	r.Get("/files", s.handleFiles)
	r.Get("/projects", s.handleProjects)
	return r
}

// Run starts the HTTP server on addr and blocks until ctx is cancelled,
// then performs a graceful shutdown bounded by shutdownGrace.
func (s *Server) Run(ctx context.Context, addr string, shutdownGrace time.Duration) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Router(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("api listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		s.logger.Info("api shutting down", "addr", addr)
		return srv.Shutdown(shutdownCtx)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleProjects returns the project list read from config_store. The
// frontend uses this to populate the project autocomplete; users can
// still type custom values that aren't in the list.
func (s *Server) handleProjects(w http.ResponseWriter, r *http.Request) {
	if s.projects == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("config_store is not configured"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	projects, err := s.projects.List(ctx)
	if err != nil {
		s.logger.Error("fetch projects from config_store failed", "err", err)
		writeError(w, http.StatusBadGateway, fmt.Errorf("fetch projects: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, projects)
}

type fileEntry struct {
	File      string    `json:"file"`
	Started   time.Time `json:"started"`
	Ended     time.Time `json:"ended"`
	RowCount  int64     `json:"row_count"`
	Projects  []string  `json:"projects"`
	SizeBytes int64     `json:"size_bytes"`
}

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	entries := s.loader.Entries()
	out := make([]fileEntry, 0, len(entries))
	for _, e := range entries {
		idx := e.Index
		out = append(out, fileEntry{
			File:      idx.File,
			Started:   idx.Started,
			Ended:     idx.Ended,
			RowCount:  idx.RowCount,
			Projects:  idx.Projects,
			SizeBytes: idx.SizeBytes,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleQuery(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	resp, err := s.engine.Execute(q)
	if err != nil {
		s.logger.Error("query failed", "err", err)
		writeError(w, http.StatusInternalServerError, fmt.Errorf("query: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// parseQuery decodes query params into a Query. Returns an error when
// neither project nor logid is set, or when a parameter is malformed.
func parseQuery(r *http.Request) (Query, error) {
	q := Query{Order: OrderDesc, Limit: 100}
	q.Project = r.URL.Query().Get("project")
	q.LogID = r.URL.Query().Get("logid")
	q.Level = r.URL.Query().Get("level")
	q.Keyword = r.URL.Query().Get("q")

	if q.Project == "" && q.LogID == "" {
		return q, errors.New("either 'project' or 'logid' query parameter is required")
	}

	// Reject a malformed keyword up front so the client gets a 400
	// instead of a query-time failure.
	if _, err := compileKeyword(q.Keyword); err != nil {
		return q, fmt.Errorf("'q' must be a valid keyword expression: %w", err)
	}

	if v := r.URL.Query().Get("from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return q, fmt.Errorf("'from' must be RFC3339: %w", err)
		}
		q.From = t
	}
	if v := r.URL.Query().Get("to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return q, fmt.Errorf("'to' must be RFC3339: %w", err)
		}
		q.To = t
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return q, fmt.Errorf("'limit' must be a positive integer")
		}
		q.Limit = n
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return q, fmt.Errorf("'offset' must be a non-negative integer")
		}
		q.Offset = n
	}
	if v := r.URL.Query().Get("order"); v != "" {
		switch v {
		case "asc":
			q.Order = OrderAsc
		case "desc":
			q.Order = OrderDesc
		default:
			return q, fmt.Errorf("'order' must be 'asc' or 'desc'")
		}
	}
	return q, nil
}

func writeJSON(w http.ResponseWriter, code int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}
