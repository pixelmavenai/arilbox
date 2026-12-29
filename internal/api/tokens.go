package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/pixelmavenai/arilbox/internal/auth"
)

type tokenListResponse struct {
	Tokens []auth.Token `json:"tokens"`
}

// handleTokenList serves GET /api/v1/auth/tokens.
func (s *Server) handleTokenList(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	list, err := s.auth.Tokens(r.Context(), sess.user.ID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, tokenListResponse{Tokens: list})
}

type tokenCreateRequest struct {
	Name      string     `json:"name"`
	ExpiresAt *time.Time `json:"expires_at"` // null or missing: never
}

type tokenCreateResponse struct {
	Token  auth.Token `json:"token"`
	Secret string     `json:"secret"` // shown once
}

// handleTokenCreate serves POST /api/v1/auth/tokens. The response is the
// only place the secret ever appears.
func (s *Server) handleTokenCreate(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	var req tokenCreateRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	setAuditTarget(r, req.Name)
	t, secret, err := s.auth.CreateToken(r.Context(), sess.user.ID, req.Name, req.ExpiresAt)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, tokenCreateResponse{Token: t, Secret: secret})
}

// handleTokenDelete serves DELETE /api/v1/auth/tokens/{id}.
func (s *Server) handleTokenDelete(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeError(w, r, auth.ErrTokenNotFound)
		return
	}
	// The audit log names the token, not just its number.
	if list, err := s.auth.Tokens(r.Context(), sess.user.ID); err == nil {
		for _, t := range list {
			if t.ID == id {
				setAuditTarget(r, t.Name)
			}
		}
	}
	if err := s.auth.DeleteToken(r.Context(), sess.user.ID, id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
