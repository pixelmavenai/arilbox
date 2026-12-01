package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pixelmavenai/arilbox/internal/db"
)

// ErrNotInstalled means no app is installed under that name.
var ErrNotInstalled = errors.New("app not installed")

// record is a row of the apps table. Settings hold secret values sealed.
type record struct {
	Name, AppID, Version string
	Manifest             *Manifest
	Settings             map[string]string
	URL                  string
	InstalledAt          time.Time
	UpdatedAt            time.Time
}

// Store persists installed apps.
type Store struct {
	db *sql.DB
}

// NewStore returns a Store on conn.
func NewStore(conn *sql.DB) *Store { return &Store{db: conn} }

const appColumns = `name, app_id, version, manifest, settings, url, installed_at, updated_at`

func (s *Store) insert(ctx context.Context, r record) error {
	m, err := json.Marshal(r.Manifest)
	if err != nil {
		return err
	}
	st, err := json.Marshal(r.Settings)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO apps (`+appColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Name, r.AppID, r.Version, string(m), string(st), r.URL, db.FormatTime(r.InstalledAt), db.FormatTime(r.UpdatedAt))
	if err != nil {
		return fmt.Errorf("insert app %s: %w", r.Name, err)
	}
	return nil
}

// update saves a new version, manifest, settings and URL.
func (s *Store) update(ctx context.Context, r record) error {
	m, err := json.Marshal(r.Manifest)
	if err != nil {
		return err
	}
	st, err := json.Marshal(r.Settings)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE apps SET version = ?, manifest = ?, settings = ?, url = ?, updated_at = ? WHERE name = ?`,
		r.Version, string(m), string(st), r.URL, db.FormatTime(r.UpdatedAt), r.Name)
	if err != nil {
		return fmt.Errorf("update app %s: %w", r.Name, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotInstalled, r.Name)
	}
	return nil
}

func (s *Store) delete(ctx context.Context, name string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM apps WHERE name = ?`, name); err != nil {
		return fmt.Errorf("delete app %s: %w", name, err)
	}
	return nil
}

func (s *Store) get(ctx context.Context, name string) (record, error) {
	r, err := scanApp(s.db.QueryRowContext(ctx, `SELECT `+appColumns+` FROM apps WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return record{}, fmt.Errorf("%w: %s", ErrNotInstalled, name)
	}
	return r, err
}

func (s *Store) list(ctx context.Context) ([]record, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+appColumns+` FROM apps ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list apps: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []record
	for rows.Next() {
		r, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanApp(row interface{ Scan(...any) error }) (record, error) {
	var r record
	var m, st, inst, upd string
	if err := row.Scan(&r.Name, &r.AppID, &r.Version, &m, &st, &r.URL, &inst, &upd); err != nil {
		return record{}, err
	}
	if err := json.NewDecoder(strings.NewReader(m)).Decode(&r.Manifest); err != nil {
		return record{}, fmt.Errorf("decode manifest of %s: %w", r.Name, err)
	}
	if err := json.Unmarshal([]byte(st), &r.Settings); err != nil {
		return record{}, fmt.Errorf("decode settings of %s: %w", r.Name, err)
	}
	var err error
	if r.InstalledAt, err = db.ParseTime(inst); err != nil {
		return record{}, err
	}
	if r.UpdatedAt, err = db.ParseTime(upd); err != nil {
		return record{}, err
	}
	return r, nil
}
