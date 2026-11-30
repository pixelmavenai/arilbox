package audit

import (
	"context"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/db"
)

func TestRecordAndRecent(t *testing.T) {
	conn, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	now := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	l := New(conn, func() time.Time { return now })
	ctx := context.Background()
	entries := []Entry{
		{Action: "auth.login_failed", Remote: "192.0.2.1", RequestID: "r1", Status: 401},
		{Username: "admin", Action: "container.create", Target: "web", Remote: "192.0.2.1", RequestID: "r2", Status: 202},
	}
	for _, e := range entries {
		if err := l.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.Recent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{entries[1], entries[0]}
	for i := range want {
		want[i].Time = now
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Recent mismatch (-want +got):\n%s", diff)
	}
}
