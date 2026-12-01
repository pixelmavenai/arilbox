package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/pixelmavenai/arilbox/internal/storage"
)

func (f *apiFixture) jobOK(t *testing.T, method, path, body string) {
	t.Helper()
	id := f.jobID(t, f.req(t, method, path, body, true))
	if j := f.waitJob(t, id); j.Status != "succeeded" {
		t.Fatalf("%s %s: job %+v", method, path, j)
	}
}

func TestCreateWithVolumesViaAPI(t *testing.T) {
	f := newAPIFixture(t)
	f.jobOK(t, "POST", "/api/v1/containers", `{"name":"web","limits":{"disk_gb":20},
		"volumes":[{"name":"data","size_gb":5,"mount":"/srv/data"}]}`)
	rec := f.req(t, "GET", "/api/v1/containers/web", "", false)
	var c containerResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Volumes) != 1 || c.Volumes[0] != (volumeBody{Name: "data", SizeGB: 5, Mount: "/srv/data", UsedBytes: 1 << 20}) ||
		c.Limits.DiskGB != 20 || c.DiskUsedBytes == nil {
		t.Errorf("container = %+v", c)
	}
	list := f.req(t, "GET", "/api/v1/containers", "", false).Body.String()
	if strings.Contains(list, "disk_used_bytes") || !strings.Contains(list, `"volumes":[{"name":"data"`) {
		t.Errorf("list = %s", list)
	}
	f.jobOK(t, "DELETE", "/api/v1/containers/web?keep_volumes=true", "")
	if got := f.storage.VolumeNames("web"); len(got) != 1 {
		t.Errorf("kept volumes = %v", got)
	}
}

func TestUpdateViaAPI(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "web")
	f.jobOK(t, "PATCH", "/api/v1/containers/web", `{"limits":{"cores":2,"memory_mb":512,"disk_gb":10},"autostart":true,"description":"x"}`)
	rec := f.req(t, "GET", "/api/v1/containers/web", "", false)
	if b := rec.Body.String(); !strings.Contains(b, `"cores":2`) || !strings.Contains(b, `"autostart":true`) || !strings.Contains(b, `"description":"x"`) {
		t.Errorf("after PATCH: %s", b)
	}
	for _, tc := range []struct{ path, body, code string }{
		{"/api/v1/containers/web", `{}`, "invalid_request"},
		{"/api/v1/containers/web", `{"limits":{"memory_mb":1}}`, "invalid_limits"},
		{"/api/v1/containers/web", `{"cpu":1}`, "invalid_request"},
		{"/api/v1/containers/ghost", `{"autostart":true}`, "container_not_found"},
	} {
		if rec := f.req(t, "PATCH", tc.path, tc.body, true); decodeError(t, rec).Code != tc.code {
			t.Errorf("PATCH %s %s = %d %s, want %s", tc.path, tc.body, rec.Code, rec.Body, tc.code)
		}
	}
	if rec := f.req(t, "PATCH", "/api/v1/containers/web", `{"autostart":false}`, false); rec.Code != http.StatusForbidden {
		t.Errorf("PATCH without CSRF header = %d", rec.Code)
	}
}

func TestSnapshotsViaAPI(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "web")
	base := "/api/v1/containers/web/snapshots"
	f.jobOK(t, "POST", base, `{"name":"one"}`)
	f.jobOK(t, "POST", base, `{"name":"two","include_volumes":true}`)

	var list snapshotListResponse
	if err := json.Unmarshal(f.req(t, "GET", base, "", false).Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Snapshots) != 2 || list.Snapshots[0].Name != "one" || list.Snapshots[1].Volumes == nil {
		t.Errorf("list = %+v", list)
	}

	for _, tc := range []struct {
		method, path, body, code string
		status                   int
	}{
		{"POST", base, `{"name":"one"}`, "snapshot_exists", 409},
		{"POST", base, `{"name":"Bad Name"}`, "invalid_name", 400},
		{"POST", base + "/one/restore", ``, "snapshot_not_latest", 409},
		{"POST", base + "/nope/restore", `{"discard_newer":true}`, "snapshot_not_found", 404},
		{"DELETE", base + "/nope", ``, "snapshot_not_found", 404},
		{"GET", "/api/v1/containers/ghost/snapshots", ``, "container_not_found", 404},
	} {
		rec := f.req(t, tc.method, tc.path, tc.body, true)
		if rec.Code != tc.status || decodeError(t, rec).Code != tc.code {
			t.Errorf("%s %s %s = %d %s, want %d %s", tc.method, tc.path, tc.body, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	rec := f.req(t, "POST", base+"/one/restore", "", true)
	if msg := decodeError(t, rec).Message; !strings.Contains(msg, "two") {
		t.Errorf("not-latest message %q does not name the newer snapshot", msg)
	}

	f.jobOK(t, "POST", base+"/one/restore", `{"discard_newer":true}`)
	f.jobOK(t, "DELETE", base+"/one", "")
	if b := f.req(t, "GET", base, "", false).Body.String(); b != "{\"snapshots\":[]}\n" {
		t.Errorf("after restore+delete: %s", b)
	}

	entries, _ := f.srv.audit.Recent(context.Background(), 20)
	found := false
	for _, e := range entries {
		if e.Action == "container.restore" && e.Target == "web@one" && e.Status == http.StatusAccepted {
			found = true
		}
	}
	if !found {
		t.Errorf("restore not audited as web@one: %+v", entries)
	}
}

type fakeUsage []storage.PoolUsage

func (f fakeUsage) Usage(context.Context) ([]storage.PoolUsage, error) { return f, nil }

func TestStorageEndpoint(t *testing.T) {
	conn := memDB(t)
	authn, tok := newAuth(t, conn, true)
	s := &testServer{Server: New(Options{Host: fakeHost{info: testHostInfo}, Auth: authn,
		Storage: fakeUsage{
			{Name: "local-zfs", Type: "zfs", Available: true, UsedBytes: 10, AvailableBytes: 90},
			{Name: "spare", Type: "zfs", Error: `ZFS pool "tank" is not imported`},
		}}), token: tok}
	rec := do(t, s, "GET", "/api/v1/storage")
	want := `{"pools":[{"name":"local-zfs","type":"zfs","available":true,"used_bytes":10,"available_bytes":90},` +
		`{"name":"spare","type":"zfs","available":false,"error":"ZFS pool \"tank\" is not imported","used_bytes":0,"available_bytes":0}]}`
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("GET /storage = %d %s", rec.Code, rec.Body)
	}
}
