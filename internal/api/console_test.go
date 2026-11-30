package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
)

func (f *apiFixture) startOK(t *testing.T, name string) {
	t.Helper()
	f.createOK(t, name)
	id := f.jobID(t, f.req(t, http.MethodPost, "/api/v1/containers/"+name+"/start", "", true))
	if j := f.waitJob(t, id); j.Status != "succeeded" {
		t.Fatalf("start %s: %+v", name, j)
	}
}

func dialConsole(t *testing.T, ts *httptest.Server, path, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+path, &websocket.DialOptions{HTTPHeader: h})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConsoleEchoResizeAndClose(t *testing.T) {
	f := newAPIFixture(t)
	f.startOK(t, "web")
	ts := httptest.NewServer(f.srv)
	t.Cleanup(ts.Close)

	ws, _, err := dialConsole(t, ts, "/api/v1/containers/web/console?cols=120&rows=40", ts.URL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageBinary, []byte("ls -l\r")); err != nil {
		t.Fatal(err)
	}
	typ, data, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(data) != "ls -l\r" {
		t.Fatalf("read = %v %q %v, want binary echo", typ, data, err)
	}
	con := f.mock.LastConsole()
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":200,"rows":50}`)); err != nil {
		t.Fatal(err)
	}
	// Malformed and out-of-range control messages are ignored.
	for _, bad := range []string{`nope`, `{"type":"resize","cols":0,"rows":5}`, `{"type":"resize","cols":5000,"rows":5}`, `{"type":"x"}`} {
		_ = ws.Write(ctx, websocket.MessageText, []byte(bad))
	}
	waitFor(t, "resize", func() bool { return len(con.Sizes()) == 2 })
	want := []arilxc.TermSize{{Cols: 120, Rows: 40}, {Cols: 200, Rows: 50}}
	if got := con.Sizes(); got[0] != want[0] || got[1] != want[1] {
		t.Errorf("sizes = %v, want %v", got, want)
	}

	_ = ws.Close(websocket.StatusNormalClosure, "bye")
	waitFor(t, "console closed after client left", con.Closed)

	entries, _ := f.srv.audit.Recent(context.Background(), 1)
	if len(entries) != 1 || entries[0].Action != "container.console" || entries[0].Target != "web" ||
		entries[0].Status != http.StatusSwitchingProtocols || entries[0].Username != "admin" {
		t.Errorf("audit = %+v", entries)
	}
}

func TestConsoleShellExitClosesSocket(t *testing.T) {
	f := newAPIFixture(t)
	f.startOK(t, "web")
	ts := httptest.NewServer(f.srv)
	t.Cleanup(ts.Close)
	ws, _, err := dialConsole(t, ts, "/api/v1/containers/web/console", ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.mock.LastConsole().Close() // the shell exits
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err = ws.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("read after shell exit = %v, want normal closure", err)
	}
}

func TestConsoleRejectsForeignOrigin(t *testing.T) {
	f := newAPIFixture(t)
	f.startOK(t, "web")
	ts := httptest.NewServer(f.srv)
	t.Cleanup(ts.Close)
	_, resp, err := dialConsole(t, ts, "/api/v1/containers/web/console", "https://evil.example")
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: err=%v resp=%v, want 403", err, resp)
	}
	waitFor(t, "console closed after refused handshake", f.mock.LastConsole().Closed)
}

func TestConsoleErrorsBeforeUpgrade(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "stopped")
	for _, tc := range []struct {
		path, code string
		status     int
	}{
		{"/api/v1/containers/stopped/console", "container_wrong_state", 409},
		{"/api/v1/containers/ghost/console", "container_not_found", 404},
		{"/api/v1/containers/Bad!/console", "invalid_name", 400},
		{"/api/v1/containers/stopped/console?cols=0", "invalid_request", 400},
		{"/api/v1/containers/stopped/console?rows=abc", "invalid_request", 400},
	} {
		rec := f.req(t, http.MethodGet, tc.path, "", false)
		if rec.Code != tc.status || decodeError(t, rec).Code != tc.code {
			t.Errorf("GET %s = %d %s, want %d %s", tc.path, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
}

func TestContainerLog(t *testing.T) {
	f := newAPIFixture(t)
	f.createOK(t, "web")
	rec := f.req(t, http.MethodGet, "/api/v1/containers/web/log?lines=50", "", false)
	var body logResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Lines == nil {
		t.Fatalf("log = %d %s", rec.Code, rec.Body)
	}
	for _, q := range []string{"?lines=0", "?lines=1001", "?lines=x"} {
		if rec := f.req(t, http.MethodGet, "/api/v1/containers/web/log"+q, "", false); rec.Code != http.StatusBadRequest {
			t.Errorf("log%s = %d", q, rec.Code)
		}
	}
	if rec := f.req(t, http.MethodGet, "/api/v1/containers/ghost/log", "", false); rec.Code != http.StatusNotFound {
		t.Errorf("log of unmanaged = %d", rec.Code)
	}
}
