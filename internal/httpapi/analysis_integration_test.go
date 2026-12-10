package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code-review-backend/internal/analysis"
)

func TestPythonReport(t *testing.T) {
	analyzer := analysis.NewPythonAnalyzer(nil)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewHandler(analyzer, logger)

	source := "def Count(value):\n    if value > 0:\n        return value\n    return 0\n\n" +
		strings.Repeat("Count(7)\n", 12) + "raise RuntimeError('this source must not be executed')\n"
	t.Run("static report", func(t *testing.T) {
		report := postPython(t, handler, source)
		if !report.Syntax.Valid || len(report.Findings) == 0 || report.Findings[0].Code != "N802" ||
			len(report.Metrics.Functions) != 1 || report.Metrics.Functions[0].Complexity != 2 ||
			report.Metrics.MaintainabilityIndex == nil || !report.ManualReview.Required {
			t.Fatalf("unexpected static report: %+v", report)
		}
		if report.AIAnalysis.Status != "model_unavailable" || report.AIAnalysis.AIProbability != nil {
			t.Fatalf("unexpected report without model: %+v", report.AIAnalysis)
		}
	})

	t.Run("syntax error", func(t *testing.T) {
		for _, source := range []string{"def broken(\n", "if True:\n", "return 1\n", "if True:\n    continue\n"} {
			report := postPython(t, handler, source)
			if report.Syntax.Valid || report.Metrics.Functions != nil ||
				report.Metrics.MaintainabilityIndex != nil || len(report.Findings) != 1 ||
				report.Findings[0].Code != "SYNTAX" || report.AIAnalysis.Status != "syntax_error" ||
				report.AIAnalysis.AIProbability != nil {
				t.Fatalf("unexpected syntax report for %q: %+v", source, report)
			}
		}
	})

	t.Run("documented report", func(t *testing.T) {
		report := postPython(t, handler, "def add(a, b):\n    return a + b\n")
		if !report.Syntax.Valid || len(report.Findings) != 0 ||
			report.Metrics.MaintainabilityIndex == nil || *report.Metrics.MaintainabilityIndex != 88.6 ||
			len(report.Metrics.Functions) != 1 || report.Metrics.Functions[0] != (analysis.FunctionMetrics{
			Name: "add", Line: 1, Complexity: 1, Length: 2, Nesting: 0,
		}) {
			t.Fatalf("unexpected report for API example: %+v", report)
		}
	})

	t.Run("Python 2 constructs are invalid", func(t *testing.T) {
		for _, source := range []string{"print 'example'\n", "exec 'example'\n", "x = 1 <> 0\n"} {
			report := postPython(t, handler, source)
			if report.Syntax.Valid || report.AIAnalysis.Status != "syntax_error" {
				t.Fatalf("expected a syntax error for %q: %+v", source, report)
			}
		}
	})

	t.Run("declared encoding", func(t *testing.T) {
		report := postPython(t, handler, "# coding: latin-1\nname = 'café'\n")
		if !report.Syntax.Valid || len(report.Findings) != 0 || report.AIAnalysis.Status != "insufficient_code" {
			t.Fatalf("unexpected report for decoded text: %+v", report)
		}
	})

	t.Run("maximum source size", func(t *testing.T) {
		report := postPython(t, handler, "#"+strings.Repeat("x", maxSourceBytes-2)+"\n")
		if !report.Syntax.Valid || report.AIAnalysis.Status != "insufficient_code" {
			t.Fatalf("unexpected report at the size limit: %+v", report)
		}
	})
}

func TestONNXReport(t *testing.T) {
	modelPath := os.Getenv("CODE_REVIEW_TEST_MODEL_PATH")
	libraryPath := os.Getenv("CODE_REVIEW_ONNX_RUNTIME_LIBRARY")
	if modelPath == "" {
		t.Skip("set CODE_REVIEW_TEST_MODEL_PATH to hurdle.onnx")
	}
	if _, err := analysis.OpenONNXModel(filepath.Join(t.TempDir(), "missing.onnx"), libraryPath); !os.IsNotExist(err) {
		t.Fatalf("opening a missing model: %v", err)
	}
	model, err := analysis.OpenONNXModel(modelPath, libraryPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := model.Close(); err != nil {
			t.Error(err)
		}
	})
	handler := NewHandler(analysis.NewPythonAnalyzer(model), slog.New(slog.NewTextHandler(io.Discard, nil)))
	source := "def Count(value):\n    if value > 0:\n        return value\n    return 0\n\n" +
		strings.Repeat("Count(7)\n", 12) + "raise RuntimeError('this source must not be executed')\n"
	t.Run("eligible source", func(t *testing.T) {
		t.Parallel()
		ai := postPython(t, handler, source).AIAnalysis
		if ai.Status != "available" || ai.AIProbability == nil || ai.ConditionalAIRatio == nil ||
			ai.EstimatedAIRatio == nil || ai.ModelVersion == nil {
			t.Fatalf("missing ONNX prediction: %+v", ai)
		}
		estimatedShare := *ai.AIProbability * *ai.ConditionalAIRatio
		if math.Abs(estimatedShare-*ai.EstimatedAIRatio) > 1e-12 {
			t.Fatal("estimated share is not the product of the other outputs")
		}
	})
	t.Run("insufficient code", func(t *testing.T) {
		t.Parallel()
		ai := postPython(t, handler, "x = 0\n"+strings.Repeat("# set x\n", 10)).AIAnalysis
		if ai.Status != "insufficient_code" || ai.AIProbability != nil {
			t.Fatalf("unexpected prediction: %+v", ai)
		}
	})
}

func postPython(t *testing.T, handler http.Handler, source string) analysis.Report {
	t.Helper()
	data, err := json.Marshal(analysis.Request{Filename: "тест.py", Language: "python", Source: source})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/analyses", bytes.NewReader(data)))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body)
	}
	var report analysis.Report
	if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
		t.Fatal(err)
	}
	if report.Filename != "тест.py" || report.Findings == nil || report.ManualReview.Reasons == nil {
		t.Fatalf("incomplete report: %+v", report)
	}
	return report
}
