package api

import (
	"errors"
	"net/http"

	"github.com/pixelmavenai/arilbox/internal/auth"
)

// handleTOTPStatus serves GET /api/v1/auth/totp.
func (s *Server) handleTOTPStatus(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	st, err := s.auth.TOTPStatus(r.Context(), sess.user.ID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, st)
}

// handleTOTPSetup serves POST /api/v1/auth/totp/setup: a new pending
// secret. The authenticator entry is labelled user@host so several servers
// can be told apart.
func (s *Server) handleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if err := decodeJSON(w, r, &struct{}{}, true); err != nil {
		s.writeError(w, r, err)
		return
	}
	label := sess.user.Username
	if info, err := s.host.Read(r.Context()); err == nil && info.Hostname != "" {
		label += "@" + info.Hostname
	}
	setup, err := s.auth.BeginTOTP(r.Context(), sess.user.ID, label)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, setup)
}

type totpCodeRequest struct {
	Code string `json:"code"`
}

type recoveryCodesResponse struct {
	RecoveryCodes []string `json:"recovery_codes"` // shown once
}

// handleTOTPEnable serves POST /api/v1/auth/totp/enable.
func (s *Server) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	if s.rateLimited(w, r) {
		return
	}
	sess, _ := sessionFrom(r.Context())
	var req totpCodeRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	codes, err := s.auth.EnableTOTP(r.Context(), sess.user.ID, req.Code, sess.token)
	if err != nil {
		s.failCode(r, err)
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, recoveryCodesResponse{RecoveryCodes: codes})
}

type totpDisableRequest struct {
	Password string `json:"password"`
	Code     string `json:"code"`
}

// handleTOTPDisable serves POST /api/v1/auth/totp/disable.
func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	if s.rateLimited(w, r) {
		return
	}
	sess, _ := sessionFrom(r.Context())
	var req totpDisableRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	err := s.auth.DisableTOTP(r.Context(), sess.user.ID, req.Password, req.Code)
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		s.failCode(r, err)
		s.writeError(w, r, errWrongPassword)
	case err != nil:
		s.failCode(r, err)
		s.writeError(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleTOTPRecoveryCodes serves POST /api/v1/auth/totp/recovery-codes.
func (s *Server) handleTOTPRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	if s.rateLimited(w, r) {
		return
	}
	sess, _ := sessionFrom(r.Context())
	var req totpCodeRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	codes, err := s.auth.RegenerateRecoveryCodes(r.Context(), sess.user.ID, req.Code)
	if err != nil {
		s.failCode(r, err)
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, recoveryCodesResponse{RecoveryCodes: codes})
}

// failCode counts a wrong code or password against the client's login
// limit, so a stolen session cannot guess codes.
func (s *Server) failCode(r *http.Request, err error) {
	if errors.Is(err, auth.ErrInvalidCode) || errors.Is(err, auth.ErrInvalidCredentials) {
		s.limiter.Fail(clientIP(r))
	}
}
