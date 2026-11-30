package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pixelmavenai/arilbox/internal/hostinfo"
)

type fakeGPUs struct {
	gpus []hostinfo.GPU
	err  error
}

func (f fakeGPUs) GPUs(context.Context) ([]hostinfo.GPU, error) { return f.gpus, f.err }

func TestGPUsEndpoint(t *testing.T) {
	f := newAPIFixture(t)
	rec := f.req(t, http.MethodGet, "/api/v1/host/gpus", "", false)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"gpus":[]}`+"\n" {
		t.Errorf("no GPU reader: %d %s", rec.Code, rec.Body)
	}

	f.srv.gpus = fakeGPUs{gpus: []hostinfo.GPU{{Index: 0, Name: "RTX 3090", UUID: "GPU-1", MemoryTotalBytes: 24 << 30, UtilizationPercent: 3, DriverVersion: "550"}}}
	rec = f.req(t, http.MethodGet, "/api/v1/host/gpus", "", false)
	var body struct {
		GPUs []map[string]any `json:"gpus"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.GPUs) != 1 {
		t.Fatalf("GET /host/gpus = %d %s", rec.Code, rec.Body)
	}
	g := body.GPUs[0]
	if g["name"] != "RTX 3090" || g["memory_total_bytes"] != float64(24<<30) || g["utilization_percent"] != float64(3) {
		t.Errorf("gpu = %v", g)
	}

	f.srv.gpus = fakeGPUs{err: errors.New("nvidia-smi exited with status 9: secret detail")}
	rec = f.req(t, http.MethodGet, "/api/v1/host/gpus", "", false)
	if rec.Code != http.StatusInternalServerError || decodeError(t, rec).Code != "internal_error" {
		t.Errorf("failing nvidia-smi: %d %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	f.srv.Server.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/host/gpus", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("without session: %d", rec.Code)
	}
}

func TestCreateWithGPUViaAPI(t *testing.T) {
	f := newAPIFixture(t)
	f.gpu.Store(true)
	id := f.jobID(t, f.req(t, http.MethodPost, "/api/v1/containers", `{"name":"ai","gpu":true,"gpus":[0],"nesting":true}`, true))
	if j := f.waitJob(t, id); j.Status != "succeeded" {
		t.Fatalf("job = %+v", j)
	}
	rec := f.req(t, http.MethodGet, "/api/v1/containers/ai", "", false)
	var c map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &c)
	if c["gpu"] != true || c["nesting"] != true {
		t.Errorf("container = %v", c)
	}
	if g, _ := c["gpus"].([]any); len(g) != 1 || g[0] != float64(0) {
		t.Errorf("gpus = %v", c["gpus"])
	}
}
