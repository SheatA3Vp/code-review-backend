package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type modelTransport func(*http.Request) (*http.Response, error)

func (transport modelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestDownloadReleaseModel(t *testing.T) {
	cacheDir := t.TempDir()
	const assetURL = "https://example.test/latest/download/hurdle.onnx"
	client := &http.Client{Transport: modelTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			t.Fatalf("method = %s", req.Method)
		}
		switch req.URL.String() {
		case assetURL:
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"/assets/hurdle.onnx"}},
				Body:       http.NoBody,
			}, nil
		case "https://example.test/assets/hurdle.onnx":
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("model bytes"))}, nil
		default:
			t.Fatalf("unexpected URL: %s", req.URL)
			return nil, nil
		}
	})}

	path, err := downloadReleaseModel(context.Background(), client, assetURL, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "model bytes" || filepath.Dir(path) != cacheDir {
		t.Fatalf("candidate = %q, data = %q, error = %v", path, data, err)
	}
}

func TestDownloadReleaseModelRejectsInvalidResponse(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		length int64
	}{
		{name: "missing asset", status: http.StatusNotFound},
		{name: "empty asset", status: http.StatusOK},
		{name: "large asset", status: http.StatusOK, length: maxModelBytes + 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			cacheDir := t.TempDir()
			client := &http.Client{Transport: modelTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: test.status, ContentLength: test.length, Body: http.NoBody}, nil
			})}
			if _, err := downloadReleaseModel(context.Background(), client, modelReleaseURL, cacheDir); err == nil {
				t.Fatal("expected a download error")
			}
			entries, err := os.ReadDir(cacheDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("cache directory entries = %v, error = %v", entries, err)
			}
		})
	}
}

func TestLoadReleaseModelKeepsValidCache(t *testing.T) {
	fixture := os.Getenv("CODE_REVIEW_TEST_MODEL_PATH")
	if fixture == "" {
		t.Skip("set CODE_REVIEW_TEST_MODEL_PATH to hurdle.onnx")
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(t.TempDir(), modelFilename)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, test := range []struct {
		name   string
		status int
		body   []byte
	}{
		{name: "download and cache valid model", status: http.StatusOK, body: data},
		{name: "reuse cache on HTTP error", status: http.StatusServiceUnavailable},
		{name: "reuse cache on invalid model", status: http.StatusOK, body: []byte("not an ONNX file")},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &http.Client{Transport: modelTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: test.status, Body: io.NopCloser(bytes.NewReader(test.body))}, nil
			})}
			model, err := loadReleaseModel(context.Background(), client, modelReleaseURL, cachePath,
				os.Getenv("CODE_REVIEW_ONNX_RUNTIME_LIBRARY"), logger)
			if err != nil {
				t.Fatal(err)
			}
			if err := model.Close(); err != nil {
				t.Fatal(err)
			}
			cached, err := os.ReadFile(cachePath)
			if err != nil || !bytes.Equal(cached, data) {
				t.Fatalf("cached model differs from fixture, error = %v", err)
			}
		})
	}
}
