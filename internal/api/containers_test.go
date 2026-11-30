package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/audit"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/storage"
)

type memStorage struct {
	mu sync.Mutex
	ds map[string]bool
}

func (m *memStorage) CanHostContainers(pool string) error {
	switch pool {
	case "local-zfs":
		return nil
	case "local-dir":
		return storage.ErrNotImplemented
	}
	return storage.ErrPoolNotFound
}

func (m *memStorage) CreateContainerFS(_ context.Context, _ string, n core.ContainerName, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ds[n.String()] = true
	return nil
}

func (m *memStorage) DestroyContainerFS(_ context.Context, _ string, n core.ContainerName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.ds, n.String())
	return nil
}

func (m *memStorage) ContainerFSExists(_ context.Context, _ string, n core.ContainerName) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ds[n.String()], nil
}

type apiFixture struct {
	srv    *testServer
	mock   *arilxc.Mock
	runner *jobs.Runner
}

func newAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	ctx := context.Background()
	conn, err := db.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	runner := jobs.NewRunner(jobs.NewSQLStore(conn), jobs.Options{})
	rctx, cancel := context.WithCancel(ctx)
	runner.Start(rctx)
	t.Cleanup(func() { cancel(); runner.Wait() })
	mock := arilxc.NewMock()
	svc := containers.New(containers.Options{
		Backend: mock, Storage: &memStorage{ds: map[string]bool{}}, Jobs: runner, Store: containers.NewStore(conn),
		Bridge: "arilbox0", DefaultStorage: "local-zfs", DefaultTpl: arilxc.Template{Distro: "debian", Release: "13"},
		RootfsPath: func(n core.ContainerName) string { return "/var/lib/lxc/" + n.String() + "/rootfs" },
	})
	authn, tok := newAuth(t, conn, true)
	al := audit.New(conn, nil)
	srv := New(Options{
		Logger: slog.New(slog.DiscardHandler), Host: fakeHost{info: testHostInfo},
		Containers: svc, Jobs: runner, Auth: authn, Audit: al, Version: "test", SSEHeartbeat: 20 * time.Millisecond,
	})
	return &apiFixture{srv: &testServer{Server: srv, token: tok, authn: authn, audit: al}, mock: mock, runner: runner}
}

func (f *apiFixture) req(t *testing.T, method, path, body string, csrf bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if csrf {
		r.Header.Set(CSRFHeader, "1")
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, r)
	return rec
}

func (f *apiFixture) jobID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body %s", rec.Code, rec.Body)
	}
	var body struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.JobID == "" {
		t.Fatalf("bad 202 body %s", rec.Body)
	}
	return body.JobID
}

func (f *apiFixture) waitJob(t *testing.T, id string) jobResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.runner.Follow(ctx, id, 0, func(jobs.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	rec := f.req(t, http.MethodGet, "/api/v1/jobs/"+id, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET job = %d %s", rec.Code, rec.Body)
	}
	var j jobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func (f *apiFixture) createOK(t *testing.T, name string) {
	t.Helper()
	id := f.jobID(t, f.req(t, http.MethodPost, "/api/v1/containers", `{"name":"`+name+`"}`, true))
	if j := f.waitJob(t, id); j.Status != "succeeded" {
		t.Fatalf("create %s: %+v", name, j)
	}
}

func TestContainerLifecycleViaAPI(t *testing.T) {
	f := newAPIFixture(t)
	body := `{"name":"web","template":{"distro":"debian","release":"13"},"storage":"local-zfs",
		"limits":{"cores":2,"memory_mb":1024,"swap_mb":0,"disk_gb":0},
		"network":{"bridge":"arilbox0","mode":"dhcp"},"gpu":false,"nesting":false,"autostart":true,"volumes":[]}`
	id := f.jobID(t, f.req(t, http.MethodPost, "/api/v1/containers", body, true))
	j := f.waitJob(t, id)
	if j.Status != "succeeded" || j.Kind != "container.create" || j.Target != "web" || j.Error != nil || len(j.Steps) != 3 {
		t.Fatalf("job = %+v", j)
	}

	rec := f.req(t, http.MethodGet, "/api/v1/containers/web", "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	var c map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &c)
	if c["state"] != "stopped" || c["template"] != "debian/13" || c["storage"] != "local-zfs" || c["autostart"] != true {
		t.Errorf("container = %v", c)
	}
	if lim := c["limits"].(map[string]any); lim["cores"] != float64(2) || lim["memory_mb"] != float64(1024) {
		t.Errorf("limits = %v", lim)
	}

	if j := f.waitJob(t, f.jobID(t, f.req(t, http.MethodPost, "/api/v1/containers/web/start", "", true))); j.Status != "succeeded" {
		t.Fatalf("start = %+v", j)
	}
	rec = f.req(t, http.MethodGet, "/api/v1/containers", "", false)
	var list struct {
		Containers []containerResponse `json:"containers"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Containers) != 1 || list.Containers[0].State != arilxc.StateRunning || len(list.Containers[0].IPv4) != 1 {
		t.Fatalf("list = %+v", list)
	}

	if j := f.waitJob(t, f.jobID(t, f.req(t, http.MethodPost, "/api/v1/containers/web/restart", "", true))); j.Status != "succeeded" {
		t.Fatalf("restart = %+v", j)
	}
	if j := f.waitJob(t, f.jobID(t, f.req(t, http.MethodPost, "/api/v1/containers/web/stop", `{"timeout_s":5}`, true))); j.Status != "succeeded" {
		t.Fatalf("stop = %+v", j)
	}
	if j := f.waitJob(t, f.jobID(t, f.req(t, http.MethodDelete, "/api/v1/containers/web?keep_volumes=false", "", true))); j.Status != "succeeded" {
		t.Fatalf("delete = %+v", j)
	}
	if rec := f.req(t, http.MethodGet, "/api/v1/containers/web", "", false); rec.Code != http.StatusNotFound {
		t.Errorf("GET after delete = %d", rec.Code)
	}
}

func TestContainerAPIErrors(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "taken")
	if err := f.mock.Create(context.Background(), arilxc.CreateSpec{Name: mustName(t, "devs-own")}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, method, path, body string
		csrf                     bool
		status                   int
		code                     string
	}{
		{"no csrf create", "POST", "/api/v1/containers", `{"name":"a"}`, false, 403, "csrf_failed"},
		{"no csrf start", "POST", "/api/v1/containers/taken/start", "", false, 403, "csrf_failed"},
		{"no csrf delete", "DELETE", "/api/v1/containers/taken", "", false, 403, "csrf_failed"},
		{"invalid name", "POST", "/api/v1/containers", `{"name":"Bad_Name"}`, true, 400, "invalid_name"},
		{"reserved name", "POST", "/api/v1/containers", `{"name":"host"}`, true, 400, "invalid_name"},
		{"invalid path name", "GET", "/api/v1/containers/Bad_Name", "", false, 400, "invalid_name"},
		{"unknown field", "POST", "/api/v1/containers", `{"name":"a","privileged":true}`, true, 400, "invalid_request"},
		{"malformed json", "POST", "/api/v1/containers", `{"name":`, true, 400, "invalid_request"},
		{"trailing data", "POST", "/api/v1/containers", `{"name":"a"} {"name":"b"}`, true, 400, "invalid_request"},
		{"empty body", "POST", "/api/v1/containers", ``, true, 400, "invalid_request"},
		{"wrong type", "POST", "/api/v1/containers", `{"name":"a","limits":{"cores":"four"}}`, true, 400, "invalid_request"},
		{"bad template", "POST", "/api/v1/containers", `{"name":"a","template":{"distro":"debian","release":"12"}}`, true, 400, "invalid_template"},
		{"bad limits", "POST", "/api/v1/containers", `{"name":"a","limits":{"memory_mb":1}}`, true, 400, "invalid_limits"},
		{"unknown pool", "POST", "/api/v1/containers", `{"name":"a","storage":"nope"}`, true, 400, "storage_not_found"},
		{"dir pool", "POST", "/api/v1/containers", `{"name":"a","storage":"local-dir"}`, true, 400, "not_implemented"},
		{"gpu", "POST", "/api/v1/containers", `{"name":"a","gpu":true}`, true, 400, "not_implemented"},
		{"nesting", "POST", "/api/v1/containers", `{"name":"a","nesting":true}`, true, 400, "not_implemented"},
		{"volumes", "POST", "/api/v1/containers", `{"name":"a","volumes":[{"name":"d","size_gb":1,"mount":"/d"}]}`, true, 400, "not_implemented"},
		{"disk quota", "POST", "/api/v1/containers", `{"name":"a","limits":{"disk_gb":5}}`, true, 400, "not_implemented"},
		{"other bridge", "POST", "/api/v1/containers", `{"name":"a","network":{"bridge":"vmbr0"}}`, true, 400, "invalid_request"},
		{"exists", "POST", "/api/v1/containers", `{"name":"taken"}`, true, 409, "container_exists"},
		{"unmanaged exists", "POST", "/api/v1/containers", `{"name":"devs-own"}`, true, 409, "container_exists"},
		{"get missing", "GET", "/api/v1/containers/nope", "", false, 404, "container_not_found"},
		{"get unmanaged", "GET", "/api/v1/containers/devs-own", "", false, 404, "container_not_found"},
		{"start missing", "POST", "/api/v1/containers/nope/start", "", true, 404, "container_not_found"},
		{"stop stopped", "POST", "/api/v1/containers/taken/stop", "", true, 409, "container_wrong_state"},
		{"stop bad timeout", "POST", "/api/v1/containers/taken/stop", `{"timeout_s":-1}`, true, 400, "invalid_request"},
		{"stop unknown field", "POST", "/api/v1/containers/taken/stop", `{"timeout":5}`, true, 400, "invalid_request"},
		{"restart stopped", "POST", "/api/v1/containers/taken/restart", "", true, 409, "container_wrong_state"},
		{"delete bad force", "DELETE", "/api/v1/containers/taken?force=maybe", "", true, 400, "invalid_request"},
		{"delete missing", "DELETE", "/api/v1/containers/nope", "", true, 404, "container_not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.req(t, tt.method, tt.path, tt.body, tt.csrf)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.status, rec.Body)
			}
			if e := decodeError(t, rec); e.Code != tt.code {
				t.Errorf("code = %q, want %q (message %q)", e.Code, tt.code, e.Message)
			}
		})
	}
}

func TestBodyTooLarge(t *testing.T) {
	f := newAPIFixture(t)
	big := `{"name":"a","description":"` + strings.Repeat("x", maxBodyBytes) + `"}`
	rec := f.req(t, http.MethodPost, "/api/v1/containers", big, true)
	if rec.Code != http.StatusBadRequest || decodeError(t, rec).Code != "invalid_request" {
		t.Fatalf("status = %d body %.200s", rec.Code, rec.Body)
	}
}

func TestDeleteRunningNeedsForce(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "web")
	f.waitJob(t, f.jobID(t, f.req(t, "POST", "/api/v1/containers/web/start", "", true)))
	rec := f.req(t, "DELETE", "/api/v1/containers/web", "", true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete running = %d", rec.Code)
	}
	if j := f.waitJob(t, f.jobID(t, f.req(t, "DELETE", "/api/v1/containers/web?force=true", "", true))); j.Status != "succeeded" || j.Steps[0].ID != "kill" {
		t.Fatalf("force delete = %+v", j)
	}
}

func TestTargetBusyViaAPI(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "web")
	block := make(chan struct{})
	defer close(block)
	if _, err := f.runner.Submit(context.Background(), jobs.Spec{Kind: "test.block", Target: "web", Steps: []jobs.Step{jobs.StepFunc{
		StepID: "block", StepLabel: "Block", RunFn: func(context.Context, *jobs.Ctx) error { <-block; return nil },
	}}}); err != nil {
		t.Fatal(err)
	}
	rec := f.req(t, "POST", "/api/v1/containers/web/start", "", true)
	if rec.Code != http.StatusConflict || decodeError(t, rec).Code != "target_busy" {
		t.Fatalf("start while busy = %d %s", rec.Code, rec.Body)
	}
}

func TestJobEndpoints(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "a")
	f.createOK(t, "b")

	rec := f.req(t, "GET", "/api/v1/jobs?limit=1", "", false)
	var list struct {
		Jobs []jobResponse `json:"jobs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Jobs) != 1 || list.Jobs[0].Target != "b" {
		t.Fatalf("jobs?limit=1 = %s", rec.Body)
	}
	for _, bad := range []string{"0", "201", "x"} {
		if rec := f.req(t, "GET", "/api/v1/jobs?limit="+bad, "", false); rec.Code != 400 {
			t.Errorf("limit=%s status = %d", bad, rec.Code)
		}
	}
	for _, path := range []string{"/api/v1/jobs/not-a-uuid", "/api/v1/jobs/01890000-0000-7000-8000-000000000000", "/api/v1/jobs/not-a-uuid/events"} {
		rec := f.req(t, "GET", path, "", false)
		if rec.Code != 404 || decodeError(t, rec).Code != "job_not_found" {
			t.Errorf("%s = %d %s", path, rec.Code, rec.Body)
		}
	}
}

type sseEvent struct {
	id, event, data string
}

func readSSE(t *testing.T, r io.Reader) (events []sseEvent, comments []string) {
	t.Helper()
	sc := bufio.NewScanner(r)
	var cur sseEvent
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur.event != "" {
				events = append(events, cur)
			}
			cur = sseEvent{}
		case strings.HasPrefix(line, ":"):
			comments = append(comments, line)
		case strings.HasPrefix(line, "id: "):
			cur.id = line[4:]
		case strings.HasPrefix(line, "event: "):
			cur.event = line[7:]
		case strings.HasPrefix(line, "data: "):
			cur.data = line[6:]
		}
	}
	return events, comments
}

func TestJobEventsSSE(t *testing.T) {
	f := newAPIFixture(t)
	ts := httptest.NewServer(f.srv)
	t.Cleanup(ts.Close)

	// A job that waits long enough for heartbeats to be sent.
	release := make(chan struct{})
	id, err := f.runner.Submit(context.Background(), jobs.Spec{Kind: "test.slow", Target: "x", Steps: []jobs.Step{jobs.StepFunc{
		StepID: "slow", StepLabel: "Slow", RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			jc.Logf("waiting")
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, func() { close(release) })

	resp, err := ts.Client().Get(ts.URL + "/api/v1/jobs/" + id + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q", ct)
	}
	events, comments := readSSE(t, resp.Body) // returns when the server ends the stream
	var types []string
	for i, e := range events {
		types = append(types, e.event)
		var ev jobs.Event
		if err := json.Unmarshal([]byte(e.data), &ev); err != nil {
			t.Fatalf("event data %q: %v", e.data, err)
		}
		if e.id != strconv.Itoa(i+1) || ev.Seq != int64(i+1) || string(ev.Type) != e.event {
			t.Errorf("event %d: id=%s seq=%d type=%s/%s", i, e.id, ev.Seq, e.event, ev.Type)
		}
	}
	want := []string{"step_started", "log", "step_finished", "job_finished"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Errorf("events = %v, want %v", types, want)
	}
	beats := 0
	for _, c := range comments {
		if c == ": heartbeat" {
			beats++
		}
	}
	if beats == 0 {
		t.Error("no heartbeat comments")
	}

	// Resume after seq 2 with Last-Event-ID.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/jobs/"+id+"/events", nil)
	req.Header.Set("Last-Event-ID", "2")
	resp2, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp2.Body.Close() }()
	resumed, _ := readSSE(t, resp2.Body)
	if len(resumed) != 2 || resumed[0].id != "3" || resumed[1].event != "job_finished" {
		t.Errorf("resumed = %+v", resumed)
	}

	if rec := f.req(t, "GET", "/api/v1/jobs/"+id+"/events?after=-1", "", false); rec.Code != 400 {
		t.Errorf("after=-1 status = %d", rec.Code)
	}
}

func TestCapabilitiesEndpoint(t *testing.T) {
	f := newAPIFixture(t)
	rec := f.req(t, "GET", "/api/v1/host/capabilities", "", false)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"zfs":true,"nvidia":false,"kvm":false,"cgroup_v2":true}` {
		t.Fatalf("capabilities = %d %s", rec.Code, rec.Body)
	}
}

func mustName(t *testing.T, s string) core.ContainerName {
	t.Helper()
	n, err := core.ParseContainerName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
