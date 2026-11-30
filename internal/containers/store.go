package containers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/db"
)

// Record is the metadata Arilbox keeps for a managed container.
type Record struct {
	Name        string
	Storage     string
	Template    string
	Limits      arilxc.Limits
	Bridge      string
	GPU         bool
	Nesting     bool
	Autostart   bool
	AppID       string
	Description string
	CreatedAt   time.Time
}

// Store persists container metadata.
type Store struct {
	db *sql.DB
}

// NewStore returns a Store on conn.
func NewStore(conn *sql.DB) *Store { return &Store{db: conn} }

// errNoRecord is returned when a name is not managed.
var errNoRecord = errors.New("no container record")

type limitsJSON struct {
	Cores    int `json:"cores"`
	MemoryMB int `json:"memory_mb"`
	SwapMB   int `json:"swap_mb"`
	DiskGB   int `json:"disk_gb"`
	PidsMax  int `json:"pids_max"`
}

// Insert adds a record; a duplicate name is arilxc.ErrExists.
func (s *Store) Insert(ctx context.Context, r Record) error {
	limits, err := json.Marshal(limitsJSON(r.Limits))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO containers (name, storage, template, limits, bridge, gpu, nesting, autostart, app_id, description, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Name, r.Storage, r.Template, string(limits), r.Bridge, r.GPU, r.Nesting, r.Autostart, r.AppID, r.Description,
		db.FormatTime(r.CreatedAt))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return fmt.Errorf("%w: %s", arilxc.ErrExists, r.Name)
		}
		return fmt.Errorf("insert container %s: %w", r.Name, err)
	}
	return nil
}

// Delete removes a record. A missing record is success.
func (s *Store) Delete(ctx context.Context, name string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM containers WHERE name = ?`, name); err != nil {
		return fmt.Errorf("delete container %s: %w", name, err)
	}
	return nil
}

const recordColumns = `name, storage, template, limits, bridge, gpu, nesting, autostart, app_id, description, created_at`

func scanRecord(row interface{ Scan(...any) error }) (Record, error) {
	var (
		r               Record
		limits, created string
	)
	if err := row.Scan(&r.Name, &r.Storage, &r.Template, &limits, &r.Bridge, &r.GPU, &r.Nesting, &r.Autostart,
		&r.AppID, &r.Description, &created); err != nil {
		return Record{}, err
	}
	var l limitsJSON
	if err := json.Unmarshal([]byte(limits), &l); err != nil {
		return Record{}, fmt.Errorf("decode limits of %s: %w", r.Name, err)
	}
	r.Limits = arilxc.Limits(l)
	var err error
	if r.CreatedAt, err = db.ParseTime(created); err != nil {
		return Record{}, err
	}
	return r, nil
}

// Get returns one record or errNoRecord.
func (s *Store) Get(ctx context.Context, name string) (Record, error) {
	r, err := scanRecord(s.db.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM containers WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, fmt.Errorf("%w: %s", errNoRecord, name)
	}
	if err != nil {
		return Record{}, fmt.Errorf("get container %s: %w", name, err)
	}
	return r, nil
}

// List returns all records sorted by name.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+recordColumns+` FROM containers ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Record
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
