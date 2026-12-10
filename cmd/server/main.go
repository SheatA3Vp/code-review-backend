package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"code-review-backend/internal/analysis"
	"code-review-backend/internal/httpapi"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	assistantDir := envOr("CODE_REVIEW_ASSISTANT_DIR", filepath.Join("..", "Code-Review-Assistant"))
	modelPath := envOr("CODE_REVIEW_MODEL_PATH", filepath.Join(assistantDir, "models", "hurdle.onnx"))
	model, err := analysis.OpenONNXModel(modelPath, os.Getenv("CODE_REVIEW_ONNX_RUNTIME_LIBRARY"))
	if err != nil {
		logger.Warn("ONNX model is unavailable", "error", err)
	} else {
		defer model.Close()
	}
	analyzer := analysis.NewPythonAnalyzer(model)

	server := &http.Server{
		Addr:              envOr("HTTP_ADDR", "127.0.0.1:8080"),
		Handler:           httpapi.NewHandler(analyzer, logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errs := make(chan error, 1)
	go func() {
		logger.Info("server starting", "address", server.Addr)
		errs <- server.ListenAndServe()
	}()
	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
