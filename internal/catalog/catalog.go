package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
)

// ErrAppNotFound means the catalog has no app with that id.
var ErrAppNotFound = errors.New("app not found in the catalog")

// maxManifest and maxIcon bound catalog files.
const (
	maxManifest = 64 << 10
	maxIcon     = 64 << 10
)

// Entry is one catalog app.
type Entry struct {
	Manifest *Manifest
	Icon     []byte // SVG; nil when the app has none
}

// Catalog is a loaded set of app manifests (SPEC §11.5).
type Catalog struct {
	apps map[string]Entry
}

// Load reads apps/<id>/app.toml (and optional icon.svg) from fsys. Invalid
// apps are left out and reported together in the error; the catalog of the
// valid ones is returned either way.
func Load(fsys fs.FS) (*Catalog, error) {
	c := &Catalog{apps: map[string]Entry{}}
	dirs, err := fs.ReadDir(fsys, "apps")
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("read catalog: %w", err)
	}
	var errs []error
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		e, err := loadApp(fsys, d.Name())
		if err != nil {
			errs = append(errs, fmt.Errorf("app %s: %w", d.Name(), err))
			continue
		}
		c.apps[e.Manifest.ID] = e
	}
	return c, errors.Join(errs...)
}

func readBounded(fsys fs.FS, name string, limit int64) ([]byte, error) {
	st, err := fs.Stat(fsys, name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, fmt.Errorf("%s: not a regular file of at most %d bytes", name, limit)
	}
	return fs.ReadFile(fsys, name)
}

func loadApp(fsys fs.FS, dir string) (Entry, error) {
	data, err := readBounded(fsys, "apps/"+dir+"/app.toml", maxManifest)
	if err != nil {
		return Entry{}, err
	}
	m, err := Parse(data)
	if err != nil {
		return Entry{}, err
	}
	if m.ID != dir {
		return Entry{}, fmt.Errorf("%w: id %q does not match its directory", ErrInvalidManifest, m.ID)
	}
	e := Entry{Manifest: m}
	icon, err := readBounded(fsys, "apps/"+dir+"/icon.svg", maxIcon)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return Entry{}, err
	case !bytes.HasPrefix(bytes.TrimSpace(icon), []byte("<svg")):
		return Entry{}, fmt.Errorf("icon.svg is not an SVG document")
	default:
		e.Icon = icon
	}
	return e, nil
}

// Get returns one app.
func (c *Catalog) Get(id string) (Entry, error) {
	e, ok := c.apps[id]
	if !ok {
		return Entry{}, fmt.Errorf("%w: %q", ErrAppNotFound, id)
	}
	return e, nil
}

// List returns all apps sorted by id.
func (c *Catalog) List() []Entry {
	out := make([]Entry, 0, len(c.apps))
	for _, id := range slices.Sorted(maps.Keys(c.apps)) {
		out = append(out, c.apps[id])
	}
	return out
}
