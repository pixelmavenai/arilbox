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
	GPUs        []int // empty means all GPUs
	Nesting     bool
	Autostart   bool
	AppID       string
	Description string
	Volumes     []VolumeRecord
	CreatedAt   time.Time
}

// VolumeRecord is a data volume as requested at create time.
type VolumeRecord struct {
	Name   string `json:"name"`
	SizeGB int    `json:"size_gb"`
	Path   string `json:"path"` // mount path inside the container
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
	vols, err := volumesJSON(r.Volumes)
	if err != nil {
		return err
	}
	gpus := r.GPUs
	if gpus == nil {
		gpus = []int{}
	}
	gpusText, err := json.Marshal(gpus)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO containers (name, storage, template, limits, bridge, gpu, gpus, nesting, autostart, app_id, description, volumes, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Name, r.Storage, r.Template, string(limits), r.Bridge, r.GPU, string(gpusText), r.Nesting, r.Autostart, r.AppID, r.Description,
		vols, db.FormatTime(r.CreatedAt))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return fmt.Errorf("%w: %s", arilxc.ErrExists, r.Name)
		}
		return fmt.Errorf("insert container %s: %w", r.Name, err)
	}
	return nil
}

func volumesJSON(v []VolumeRecord) (string, error) {
	if v == nil {
		v = []VolumeRecord{}
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// Update saves the changeable fields (limits, autostart, description) of an
// existing record; a missing record is errNoRecord.
func (s *Store) Update(ctx context.Context, r Record) error {
	limits, err := json.Marshal(limitsJSON(r.Limits))
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE containers SET limits = ?, autostart = ?, description = ? WHERE name = ?`,
		string(limits), r.Autostart, r.Description, r.Name)
	if err != nil {
		return fmt.Errorf("update container %s: %w", r.Name, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", errNoRecord, r.Name)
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

const recordColumns = `name, storage, template, limits, bridge, gpu, gpus, nesting, autostart, app_id, description, volumes, created_at`

func scanRecord(row interface{ Scan(...any) error }) (Record, error) {
	var (
		r                           Record
		limits, vols, gpus, created string
	)
	if err := row.Scan(&r.Name, &r.Storage, &r.Template, &limits, &r.Bridge, &r.GPU, &gpus, &r.Nesting, &r.Autostart,
		&r.AppID, &r.Description, &vols, &created); err != nil {
		return Record{}, err
	}
	var l limitsJSON
	if err := json.Unmarshal([]byte(limits), &l); err != nil {
		return Record{}, fmt.Errorf("decode limits of %s: %w", r.Name, err)
	}
	r.Limits = arilxc.Limits(l)
	if err := json.Unmarshal([]byte(vols), &r.Volumes); err != nil {
		return Record{}, fmt.Errorf("decode volumes of %s: %w", r.Name, err)
	}
	if err := json.Unmarshal([]byte(gpus), &r.GPUs); err != nil {
		return Record{}, fmt.Errorf("decode gpus of %s: %w", r.Name, err)
	}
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
