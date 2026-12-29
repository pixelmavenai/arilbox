package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/auth"
	"github.com/pixelmavenai/arilbox/internal/catalog"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/metrics"
	"github.com/pixelmavenai/arilbox/internal/storage"
)

// apiError is an error with a stable code and HTTP status (SPEC §7).
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

var (
	errNotFound         = &apiError{http.StatusNotFound, "not_found", "Resource not found"}
	errMethodNotAllowed = &apiError{http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed"}
	errInternal         = &apiError{http.StatusInternalServerError, "internal_error", "Internal server error"}
	errCSRF             = &apiError{http.StatusForbidden, "csrf_failed", "Missing header X-Arilbox-Request: 1"}
)

// errorMapping maps sentinel errors to status and stable code. The first
// match wins. For these errors the message is the error text, which is built
// only from our own wording and validated values (never stderr or paths).
var errorMapping = []struct {
	err    error
	status int
	code   string
}{
	{errBadRequest, http.StatusBadRequest, "invalid_request"},
	{auth.ErrWeakPassword, http.StatusBadRequest, "weak_password"},
	{auth.ErrInvalidCredentials, http.StatusUnauthorized, "invalid_credentials"},
	{auth.ErrInvalidSetupToken, http.StatusForbidden, "invalid_setup_token"},
	{auth.ErrSetupNotNeeded, http.StatusConflict, "setup_not_needed"},
	{auth.ErrInvalidToken, http.StatusBadRequest, "invalid_request"},
	{auth.ErrTOTPRequired, http.StatusUnauthorized, "totp_required"},
	{auth.ErrInvalidCode, http.StatusUnauthorized, "invalid_code"},
	{auth.ErrTOTPEnabled, http.StatusConflict, "totp_enabled"},
	{auth.ErrTOTPNotEnabled, http.StatusConflict, "totp_not_enabled"},
	{auth.ErrTOTPNoSetup, http.StatusConflict, "totp_no_setup"},
	{auth.ErrTOTPUnavailable, http.StatusServiceUnavailable, "totp_unavailable"},
	{auth.ErrTokenExists, http.StatusConflict, "token_exists"},
	{auth.ErrTooManyTokens, http.StatusConflict, "too_many_tokens"},
	{auth.ErrTokenNotFound, http.StatusNotFound, "token_not_found"},
	{core.ErrInvalidName, http.StatusBadRequest, "invalid_name"},
	{metrics.ErrInvalidRange, http.StatusBadRequest, "invalid_request"},
	{containers.ErrInvalidRequest, http.StatusBadRequest, "invalid_request"},
	{arilxc.ErrInvalidLimits, http.StatusBadRequest, "invalid_limits"},
	{arilxc.ErrInvalidTemplate, http.StatusBadRequest, "invalid_template"},
	{containers.ErrGPUUnavailable, http.StatusBadRequest, "gpu_unavailable"},
	{catalog.ErrInvalidSettings, http.StatusBadRequest, "invalid_settings"},
	{catalog.ErrInsufficient, http.StatusBadRequest, "insufficient_resources"},
	{catalog.ErrNotImplemented, http.StatusBadRequest, "not_implemented"},
	{catalog.ErrAppNotFound, http.StatusNotFound, "app_not_found"},
	{catalog.ErrNotInstalled, http.StatusNotFound, "app_not_installed"},
	{catalog.ErrUpToDate, http.StatusConflict, "app_up_to_date"},
	{arilxc.ErrNotImplemented, http.StatusBadRequest, "not_implemented"},
	{storage.ErrNotImplemented, http.StatusBadRequest, "not_implemented"},
	{storage.ErrPoolNotFound, http.StatusBadRequest, "storage_not_found"},
	{storage.ErrPoolUnavailable, http.StatusConflict, "storage_unavailable"},
	{storage.ErrQuotaBelowUsage, http.StatusBadRequest, "invalid_limits"},
	{storage.ErrSnapshotNotFound, http.StatusNotFound, "snapshot_not_found"},
	{storage.ErrSnapshotExists, http.StatusConflict, "snapshot_exists"},
	{arilxc.ErrNotFound, http.StatusNotFound, "container_not_found"},
	{jobs.ErrNotFound, http.StatusNotFound, "job_not_found"},
	{arilxc.ErrExists, http.StatusConflict, "container_exists"},
	{arilxc.ErrWrongState, http.StatusConflict, "container_wrong_state"},
	{jobs.ErrTargetBusy, http.StatusConflict, "target_busy"},
	{jobs.ErrShuttingDown, http.StatusServiceUnavailable, "shutting_down"},
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// classify returns the API error for err; ok is false for unexpected errors.
func classify(err error) (ae *apiError, ok bool) {
	if errors.As(err, &ae) {
		return ae, true
	}
	var nl *storage.NotLatestError
	if errors.As(err, &nl) {
		return &apiError{Status: http.StatusConflict, Code: "snapshot_not_latest", Message: nl.Error()}, true
	}
	for _, m := range errorMapping {
		if errors.Is(err, m.err) {
			return &apiError{Status: m.status, Code: m.code, Message: err.Error()}, true
		}
	}
	return errInternal, false
}

// writeError maps err to a status and stable code and writes the standard
// error body. Unknown errors become 500 internal_error; their details go only
// to the log, tagged with the request ID.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	ae, ok := classify(err)
	if !ok {
		s.log.ErrorContext(r.Context(), "request failed",
			slog.String("request_id", requestIDFrom(r.Context())),
			slog.String("error", err.Error()))
	}
	s.writeJSON(w, ae.Status, errorBody{Error: errorDetail{Code: ae.Code, Message: ae.Message}})
}
