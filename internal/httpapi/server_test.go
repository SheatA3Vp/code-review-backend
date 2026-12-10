package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"code-review-backend/internal/analysis"
)

type stubAnalyzer func(context.Context, analysis.Request) (analysis.Report, error)

func (stub stubAnalyzer) Analyze(ctx context.Context, request analysis.Request) (analysis.Report, error) {
	return stub(ctx, request)
}

func testHandler(stub stubAnalyzer) http.Handler {
	return NewHandler(stub, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestAnalyze(t *testing.T) {
	handler := testHandler(func(_ context.Context, r analysis.Request) (analysis.Report, error) {
		return analysis.Report{Filename: r.Filename}, nil
	})
	tests := []struct {
		name, body string
		status     int
	}{
		{"valid", `{"filename":"main.py","language":"python","source":"print(1)"}`, http.StatusOK},
		{"empty source", `{"filename":"main.py","language":"python","source":""}`, http.StatusOK},
		{"missing source", `{"filename":"main.py","language":"python"}`, http.StatusBadRequest},
		{"null source", `{"filename":"main.py","language":"python","source":null}`, http.StatusBadRequest},
		{"invalid JSON", `{`, http.StatusBadRequest},
		{"unknown field", `{"filename":"main.py","language":"python","source":"","other":1}`, http.StatusBadRequest},
		{"multiple objects", `{"filename":"main.py","language":"python","source":""} {}`, http.StatusBadRequest},
		{"unsupported language", `{"filename":"main.go","language":"go","source":"x"}`, http.StatusBadRequest},
		{"wrong extension", `{"filename":"main.txt","language":"python","source":"x"}`, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/analyses", strings.NewReader(tt.body))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != tt.status {
				t.Fatalf("status = %d, want %d; body: %s", response.Code, tt.status, response.Body)
			}
		})
	}
}

func TestAnalyzeSizeLimits(t *testing.T) {
	handler := testHandler(func(_ context.Context, request analysis.Request) (analysis.Report, error) {
		if len(request.Source) != maxSourceBytes {
			t.Fatalf("analyzed %d bytes, want %d", len(request.Source), maxSourceBytes)
		}
		return analysis.Report{}, nil
	})

	for _, test := range []struct {
		name   string
		size   int
		status int
	}{
		{"at limit", maxSourceBytes, http.StatusOK},
		{"over limit", maxSourceBytes + 1, http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := io.MultiReader(
				strings.NewReader(`{"filename":"main.py","language":"python","source":"`),
				strings.NewReader(strings.Repeat("x", test.size)),
				strings.NewReader(`"}`),
			)
			request := httptest.NewRequest(http.MethodPost, "/api/v1/analyses", body)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d", response.Code, test.status)
			}
		})
	}

	request := httptest.NewRequest(http.MethodPost, "/api/v1/analyses", nil)
	request.ContentLength = maxRequestBytes + 1
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request status = %d", response.Code)
	}
}

func TestHealth(t *testing.T) {
	handler := testHandler(nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health", nil))
	var health map[string]string
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || health["status"] != "ok" {
		t.Fatalf("health = %d %v", response.Code, health)
	}
}

func TestAnalysisErrors(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		status int
	}{
		{"invalid source", analysis.ErrInvalidSource, http.StatusUnprocessableEntity},
		{"timeout", context.DeadlineExceeded, http.StatusGatewayTimeout},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := testHandler(func(_ context.Context, _ analysis.Request) (analysis.Report, error) {
				return analysis.Report{}, test.err
			})
			request := httptest.NewRequest(http.MethodPost, "/api/v1/analyses",
				strings.NewReader(`{"filename":"main.py","language":"python","source":""}`))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d", response.Code, test.status)
			}
		})
	}
}
