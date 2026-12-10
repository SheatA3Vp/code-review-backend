package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"code-review-backend/internal/analysis"
)

const (
	modelFilename        = "hurdle.onnx"
	modelReleaseURL      = "https://github.com/HYG0/Code-Review-Assistant/releases/latest/download/" + modelFilename
	modelDownloadTimeout = 10 * time.Second
	maxModelBytes        = 64 << 20
)

func loadStartupModel(ctx context.Context, logger *slog.Logger) (*analysis.ONNXModel, error) {
	libraryPath := os.Getenv("CODE_REVIEW_ONNX_RUNTIME_LIBRARY")
	if path := os.Getenv("CODE_REVIEW_MODEL_PATH"); path != "" {
		return analysis.OpenONNXModel(path, libraryPath)
	}

	cacheDir := os.Getenv("CODE_REVIEW_MODEL_CACHE_DIR")
	if cacheDir == "" {
		userCache, err := os.UserCacheDir()
		if err != nil {
			return nil, fmt.Errorf("resolve model cache directory: %w", err)
		}
		cacheDir = filepath.Join(userCache, "code-review-backend")
	}

	ctx, cancel := context.WithTimeout(ctx, modelDownloadTimeout)
	defer cancel()
	return loadReleaseModel(ctx, http.DefaultClient, modelReleaseURL, filepath.Join(cacheDir, modelFilename), libraryPath, logger)
}

func loadReleaseModel(ctx context.Context, client *http.Client, url, cachePath, libraryPath string, logger *slog.Logger) (*analysis.ONNXModel, error) {
	candidate, updateErr := downloadReleaseModel(ctx, client, url, filepath.Dir(cachePath))
	if updateErr == nil {
		defer os.Remove(candidate)
		var model *analysis.ONNXModel
		model, updateErr = analysis.OpenONNXModel(candidate, libraryPath)
		if updateErr == nil {
			if err := os.Rename(candidate, cachePath); err != nil {
				logger.Warn("could not cache release model", "path", cachePath, "error", err)
			} else {
				logger.Info("loaded ONNX release model", "cache_path", cachePath)
			}
			return model, nil
		}
		updateErr = fmt.Errorf("open downloaded ONNX model: %w", updateErr)
	}

	cached, err := analysis.OpenONNXModel(cachePath, libraryPath)
	if err != nil {
		return nil, errors.Join(updateErr, fmt.Errorf("open cached ONNX model: %w", err))
	}
	logger.Warn("using cached ONNX model", "path", cachePath, "error", updateErr)
	return cached, nil
}

func downloadReleaseModel(ctx context.Context, client *http.Client, url, cacheDir string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download ONNX release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download ONNX release: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxModelBytes {
		return "", errors.New("ONNX release model exceeds the download size limit")
	}

	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return "", fmt.Errorf("create model cache directory: %w", err)
	}
	file, err := os.CreateTemp(cacheDir, ".hurdle-*.onnx")
	if err != nil {
		return "", fmt.Errorf("create temporary model file: %w", err)
	}
	size, copyErr := io.Copy(file, io.LimitReader(resp.Body, maxModelBytes+1))
	writeErr := errors.Join(copyErr, file.Close())
	if writeErr != nil || size == 0 || size > maxModelBytes {
		os.Remove(file.Name())
		switch {
		case writeErr != nil:
			return "", fmt.Errorf("save downloaded ONNX model: %w", writeErr)
		case size == 0:
			return "", errors.New("ONNX release model is empty")
		default:
			return "", errors.New("ONNX release model exceeds the download size limit")
		}
	}
	return file.Name(), nil
}
