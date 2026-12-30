package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/config"
	"github.com/gofiber/fiber/v2"
	"github.com/netcracker/qubership-core-lib-go/v3/configloader"
	"github.com/prometheus/client_golang/prometheus"
)

func TestMain(m *testing.M) {
	configloader.InitWithSourcesArray([]*configloader.PropertySource{configloader.EnvPropertySource()})
	os.Exit(m.Run())
}

func TestHealthAndReadinessDuringShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app, err := newApp(ctx, testSettings())
	if err != nil {
		t.Fatalf("newApp() error = %v", err)
	}
	assertHealthResponse(t, app, "/health", http.StatusOK, `{"status":"UP"}`)
	assertHealthResponse(t, app, "/ready", http.StatusOK, `{"status":"UP"}`)

	cancel()
	assertHealthResponse(t, app, "/health", http.StatusOK, `{"status":"UP"}`)
	assertHealthResponse(t, app, "/ready", http.StatusServiceUnavailable, `{"status":"PROBLEM"}`)
}

func TestMetricsDisabled(t *testing.T) {
	app, err := newApp(context.Background(), testSettings())
	if err != nil {
		t.Fatalf("newApp() error = %v", err)
	}
	status, body := request(t, app, http.MethodGet, "/prometheus")
	if status != http.StatusNotFound {
		t.Errorf("GET /prometheus = %d, body %q; want %d with monitoring disabled", status, body, http.StatusNotFound)
	}
}

func TestMetricsEnabled(t *testing.T) {
	previousRegisterer, previousGatherer := prometheus.DefaultRegisterer, prometheus.DefaultGatherer
	registry := prometheus.NewRegistry()
	prometheus.DefaultRegisterer, prometheus.DefaultGatherer = registry, registry
	t.Cleanup(func() {
		prometheus.DefaultRegisterer, prometheus.DefaultGatherer = previousRegisterer, previousGatherer
	})
	cfg := testSettings()
	cfg.MonitoringEnabled = true
	app, err := newApp(context.Background(), cfg)
	if err != nil {
		t.Fatalf("newApp() error = %v", err)
	}
	status, body := request(t, app, http.MethodPost, "/api/v1/branches")
	if status != http.StatusUnauthorized {
		t.Fatalf("POST /api/v1/branches without a token = %d, body %q; want %d", status, body, http.StatusUnauthorized)
	}

	const counter = `http_request_status{method="post",path="/api/v1/branches",status="401"} 1`
	const histogram = `http_request_time_count{method="post",path="/api/v1/branches",status="401"} 1`
	// The Fiber monitoring library records request metrics asynchronously.
	deadline := time.Now().Add(2 * time.Second)
	for {
		status, body := request(t, app, http.MethodGet, "/prometheus")
		if status != http.StatusOK {
			t.Fatalf("GET /prometheus = %d, body %q; want %d", status, body, http.StatusOK)
		}
		if strings.Contains(body, counter) && strings.Contains(body, histogram) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET /prometheus = %q; want metrics containing %q and %q", body, counter, histogram)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func testSettings() config.Settings {
	return config.Settings{
		Provider:         "github",
		APIURL:           "https://127.0.0.1:1",
		Repository:       "owner/repo",
		GitToken:         "test-git-token",
		ServiceToken:     "test-service-token",
		ListenAddr:       ":8080",
		BatchArchiveRoot: "/",
		BatchArchiveSize: 25 << 20,
		BatchFlowSize:    64 << 20,
	}
}

func assertHealthResponse(t *testing.T, app *fiber.App, path string, wantStatus int, wantBody string) {
	t.Helper()
	status, body := request(t, app, http.MethodGet, path)
	if status != wantStatus || body != wantBody {
		t.Errorf("GET %s = %d, %q; want %d, %q", path, status, body, wantStatus, wantBody)
	}
}

func request(t *testing.T, app *fiber.App, method, path string) (int, string) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(method, path, nil))
	if err != nil {
		t.Fatalf("%s %s error = %v", method, path, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close %s %s response: %v", method, path, err)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s response: %v", method, path, err)
	}
	return resp.StatusCode, string(body)
}
