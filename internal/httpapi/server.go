package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"code-review-backend/internal/analysis"
)

const (
	maxSourceBytes = 20 << 20
	// A byte in source can require up to six bytes of JSON escaping.
	maxRequestBytes  = 6*maxSourceBytes + (8 << 10)
	maxFilenameBytes = 1024
	maxConcurrent    = 2
	analysisTimeout  = 10 * time.Second
)

type server struct {
	analyzer analysis.Analyzer
	logger   *slog.Logger
	inFlight chan struct{}
}

func NewHandler(analyzer analysis.Analyzer, logger *slog.Logger) http.Handler {
	s := &server{
		analyzer: analyzer,
		logger:   logger,
		inFlight: make(chan struct{}, maxConcurrent),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("POST /api/v1/analyses", s.analyze)
	return mux
}

func (s *server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *server) analyze(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > maxRequestBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "request is too large")
		return
	}
	select {
	case s.inFlight <- struct{}{}:
		defer func() { <-s.inFlight }()
	default:
		writeError(w, http.StatusServiceUnavailable, "analysis service is busy")
		return
	}

	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	decoder.DisallowUnknownFields()
	var payload struct {
		Filename string  `json:"filename"`
		Language string  `json:"language"`
		Source   *string `json:"source"`
	}
	if err := decoder.Decode(&payload); err != nil {
		writeRequestError(w, err)
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeRequestError(w, err)
		return
	}
	if payload.Language != "python" {
		writeError(w, http.StatusBadRequest, "language must be python")
		return
	}
	if len(payload.Filename) > maxFilenameBytes || !strings.HasSuffix(strings.ToLower(payload.Filename), ".py") {
		writeError(w, http.StatusBadRequest, "filename must identify a Python file")
		return
	}
	if payload.Source == nil {
		writeError(w, http.StatusBadRequest, "source must be a string")
		return
	}
	if len(*payload.Source) > maxSourceBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "source is too large")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), analysisTimeout)
	defer cancel()
	report, err := s.analyzer.Analyze(ctx, analysis.Request{
		Filename: payload.Filename,
		Language: payload.Language,
		Source:   *payload.Source,
	})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "analysis timed out")
	case errors.Is(err, context.Canceled):
		return
	case errors.Is(err, analysis.ErrInvalidSource):
		writeError(w, http.StatusUnprocessableEntity, "source could not be analyzed")
	case err != nil:
		s.logger.Error("analysis failed", "error", err)
		writeError(w, http.StatusInternalServerError, "analysis failed")
	default:
		writeJSON(w, http.StatusOK, report)
	}
}

func writeRequestError(w http.ResponseWriter, err error) {
	var sizeError *http.MaxBytesError
	if errors.As(err, &sizeError) {
		writeError(w, http.StatusRequestEntityTooLarge, "request is too large")
		return
	}
	writeError(w, http.StatusBadRequest, "request must contain one valid JSON object")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
