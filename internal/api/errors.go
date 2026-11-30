package api

import (
	"errors"
	"log/slog"
	"net/http"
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
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeError maps err to a status and stable code and writes the standard
// error body. Unknown errors become 500 internal_error; their details go only
// to the log, tagged with the request ID.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError
	if !errors.As(err, &ae) {
		s.log.ErrorContext(r.Context(), "request failed",
			slog.String("request_id", requestIDFrom(r.Context())),
			slog.String("error", err.Error()))
		ae = errInternal
	}
	s.writeJSON(w, ae.Status, errorBody{Error: errorDetail{Code: ae.Code, Message: ae.Message}})
}
