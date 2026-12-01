package api

import (
	"net/http"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/catalog"
	"github.com/pixelmavenai/arilbox/internal/core"
)

type resourcesBody struct {
	Cores    int `json:"cores"`
	MemoryMB int `json:"memory_mb"`
	DiskGB   int `json:"disk_gb"`
}

type catalogSummary struct {
	ID          string        `json:"id"`
	Version     string        `json:"version"`
	Category    string        `json:"category"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	ThirdParty  bool          `json:"third_party"`
	GPU         string        `json:"gpu"`
	Resources   resourcesBody `json:"resources"`
	HasIcon     bool          `json:"has_icon"`
}

type settingBody struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Help     string   `json:"help,omitempty"`
	Type     string   `json:"type"`
	Options  []string `json:"options,omitempty"`
	Default  any      `json:"default,omitempty"`
	Required bool     `json:"required"`
	Generate bool     `json:"generate"`
}

type catalogVolumeBody struct {
	Name   string `json:"name"`
	SizeGB int    `json:"size_gb"`
	Backup bool   `json:"backup"`
}

type portBody struct {
	Name     string `json:"name"`
	Internal int    `json:"internal"`
	Expose   string `json:"expose"`
}

type catalogDetail struct {
	catalogSummary
	Services []string            `json:"services"`
	Images   []string            `json:"images"`
	Volumes  []catalogVolumeBody `json:"volumes"`
	Ports    []portBody          `json:"ports"`
	Settings []settingBody       `json:"settings"`
}

func toSummary(e catalog.Entry) catalogSummary {
	m := e.Manifest
	return catalogSummary{
		ID: m.ID, Version: m.Version, Category: m.Category, Name: m.Name["en"], Description: m.Description["en"],
		ThirdParty: m.ThirdParty, GPU: m.Resources.GPU, HasIcon: e.Icon != nil,
		Resources: resourcesBody{Cores: m.Resources.Cores, MemoryMB: m.Resources.MemoryMB, DiskGB: m.Resources.DiskGB},
	}
}

// handleCatalogList serves GET /api/v1/catalog.
func (s *Server) handleCatalogList(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Apps []catalogSummary `json:"apps"`
	}{Apps: []catalogSummary{}}
	for _, e := range s.catalog().List() {
		out.Apps = append(out.Apps, toSummary(e))
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleCatalogGet serves GET /api/v1/catalog/{app_id}: the manifest
// summary plus the settings form schema.
func (s *Server) handleCatalogGet(w http.ResponseWriter, r *http.Request) {
	e, err := s.catalog().Get(r.PathValue("app_id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	m := e.Manifest
	d := catalogDetail{catalogSummary: toSummary(e), Images: m.Images(), Volumes: []catalogVolumeBody{}, Ports: []portBody{}, Settings: []settingBody{}}
	for _, svc := range m.RunServices() {
		d.Services = append(d.Services, svc.Name)
	}
	for _, v := range m.Volumes {
		d.Volumes = append(d.Volumes, catalogVolumeBody{Name: v.Name, SizeGB: v.SizeGB, Backup: v.Backup})
	}
	for _, p := range m.Ports {
		d.Ports = append(d.Ports, portBody{Name: p.Name, Internal: p.Internal, Expose: p.Expose})
	}
	for _, st := range m.Settings {
		d.Settings = append(d.Settings, settingBody{
			Key: st.Key, Label: st.Label["en"], Help: st.Help["en"], Type: st.Type, Options: st.Options,
			Default: st.Default, Required: st.Required, Generate: st.Generate,
		})
	}
	s.writeJSON(w, http.StatusOK, d)
}

// iconCSP lets an icon draw nothing but itself: no scripts, no fetches.
const iconCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

// handleCatalogIcon serves GET /api/v1/catalog/{app_id}/icon (SVG).
func (s *Server) handleCatalogIcon(w http.ResponseWriter, r *http.Request) {
	e, err := s.catalog().Get(r.PathValue("app_id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if e.Icon == nil {
		s.writeError(w, r, errNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("Content-Security-Policy", iconCSP)
	h.Set("Cache-Control", "private, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(e.Icon)
}

type installRequest struct {
	AppID    string         `json:"app_id"`
	Name     string         `json:"name"`
	Settings map[string]any `json:"settings"`
}

// handleAppInstall serves POST /api/v1/apps → 202 job.
func (s *Server) handleAppInstall(w http.ResponseWriter, r *http.Request) {
	var req installRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	name, err := core.ParseContainerName(req.Name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	setAuditTarget(r, name.String())
	s.accepted(w, r)(s.apps.Install(r.Context(), catalog.InstallRequest{AppID: req.AppID, Name: name, Settings: req.Settings}))
}

type appResponse struct {
	Name             string            `json:"name"`
	AppID            string            `json:"app_id"`
	AppName          string            `json:"app_name"`
	Version          string            `json:"version"`
	AvailableVersion string            `json:"available_version"`
	UpdateAvailable  bool              `json:"update_available"`
	State            arilxc.State      `json:"state"`
	Health           string            `json:"health"`
	URL              string            `json:"url"`
	IPv4             []string          `json:"ipv4"`
	Settings         map[string]string `json:"settings"`
	InstalledAt      time.Time         `json:"installed_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

// handleAppList serves GET /api/v1/apps: installed apps with live state
// and health. Secret settings are never included.
func (s *Server) handleAppList(w http.ResponseWriter, r *http.Request) {
	list, err := s.apps.List(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := struct {
		Apps []appResponse `json:"apps"`
	}{Apps: []appResponse{}}
	for _, a := range list {
		out.Apps = append(out.Apps, appResponse{
			Name: a.Name, AppID: a.AppID, AppName: a.Manifest.Name["en"], Version: a.Version,
			AvailableVersion: a.AvailableVersion, UpdateAvailable: a.UpdateAvailable, State: a.State, Health: a.Health,
			URL: a.URL, IPv4: nonNil(a.IPv4), Settings: a.Settings, InstalledAt: a.InstalledAt.UTC(), UpdatedAt: a.UpdatedAt.UTC(),
		})
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleAppUpdate serves POST /api/v1/apps/{name}/update → 202 job.
func (s *Server) handleAppUpdate(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.accepted(w, r)(s.apps.Update(r.Context(), name))
}

// handleAppUninstall serves DELETE /api/v1/apps/{name}?keep_data=bool → 202 job.
func (s *Server) handleAppUninstall(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	keep, err := queryBool(r, "keep_data")
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.accepted(w, r)(s.apps.Uninstall(r.Context(), name, keep))
}
