package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/metrics"
)

func TestMetricsEndpoints(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "web")
	now := time.Now().Truncate(time.Minute)
	gpu := 40.0
	for i := range 3 {
		at := now.Add(-time.Duration(i) * time.Minute)
		if err := f.metrics.Record(context.Background(),
			&metrics.HostSample{Time: at, CPUPercent: 10, MemoryUsedBytes: 1, MemoryTotalBytes: 2, GPUPercent: &gpu},
			[]metrics.ContainerSample{{Name: "web", Time: at, CPUCores: 0.25, MemoryBytes: 64}}); err != nil {
			t.Fatal(err)
		}
	}

	rec := f.req(t, "GET", "/api/v1/host/metrics?range=6h", "", false)
	var host struct {
		Range       string `json:"range"`
		StepSeconds int    `json:"step_seconds"`
		Points      []struct {
			T          time.Time `json:"t"`
			CPUPercent float64   `json:"cpu_percent"`
			GPUPercent *float64  `json:"gpu_percent"`
		} `json:"points"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &host) != nil {
		t.Fatalf("host metrics = %d %s", rec.Code, rec.Body)
	}
	if host.Range != "6h" || host.StepSeconds != 60 || len(host.Points) != 3 || host.Points[0].CPUPercent != 10 ||
		host.Points[0].GPUPercent == nil || *host.Points[0].GPUPercent != 40 || host.Points[0].T.Location() != time.UTC {
		t.Errorf("host metrics = %s", rec.Body)
	}

	rec = f.req(t, "GET", "/api/v1/containers/web/metrics", "", false)
	var cont struct {
		Range  string `json:"range"`
		Points []struct {
			CPUCores    float64 `json:"cpu_cores"`
			MemoryBytes uint64  `json:"memory_bytes"`
		} `json:"points"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &cont) != nil ||
		cont.Range != "1h" || len(cont.Points) != 3 || cont.Points[0].CPUCores != 0.25 || cont.Points[0].MemoryBytes != 64 {
		t.Errorf("container metrics = %d %s", rec.Code, rec.Body)
	}

	for _, tc := range []struct {
		path string
		code int
	}{
		{"/api/v1/host/metrics?range=2h", http.StatusBadRequest},
		{"/api/v1/containers/web/metrics?range=7d", http.StatusBadRequest},
		{"/api/v1/containers/nope/metrics", http.StatusNotFound},
		{"/api/v1/containers/Bad_Name/metrics", http.StatusBadRequest},
	} {
		if rec := f.req(t, "GET", tc.path, "", false); rec.Code != tc.code {
			t.Errorf("GET %s = %d, want %d: %s", tc.path, rec.Code, tc.code, rec.Body)
		}
	}
}

func TestMetricsNeedLogin(t *testing.T) {
	f := newAPIFixture(t)
	rec := httptest.NewRecorder()
	f.srv.Server.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/host/metrics", nil)) // no cookie
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("without session = %d", rec.Code)
	}
}

func TestMetricsEmpty(t *testing.T) {
	f := newAPIFixture(t)
	rec := f.req(t, "GET", "/api/v1/host/metrics", "", false)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"range\":\"1h\",\"step_seconds\":60,\"points\":[]}\n" {
		t.Errorf("empty = %d %q", rec.Code, rec.Body)
	}
}
