package api

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/pixelmavenai/arilbox/internal/audit"
	"github.com/pixelmavenai/arilbox/internal/auth"
	"github.com/pixelmavenai/arilbox/internal/core"
)

// SessionCookie is the name of the session cookie (SPEC §12).
const SessionCookie = "arilbox_session"

// AuthService is what the auth endpoints and the session check need.
type AuthService interface {
	SetupNeeded(ctx context.Context) (bool, error)
	Setup(ctx context.Context, token string, username core.Username, password string) (auth.User, string, error)
	Login(ctx context.Context, username, password string) (auth.User, string, error)
	Session(ctx context.Context, token string) (auth.User, error)
	Logout(ctx context.Context, token string) error
	ChangePassword(ctx context.Context, userID int64, current, newPassword, keepToken string) error
}

// Auditor records audit entries.
type Auditor interface {
	Record(ctx context.Context, e audit.Entry) error
}

var (
	errUnauthorized  = &apiError{http.StatusUnauthorized, "unauthorized", "Log in first"}
	errWrongPassword = &apiError{http.StatusBadRequest, "wrong_password", "The current password is wrong"}
)

// session is the authenticated caller, stored in the request context.
type session struct {
	user  auth.User
	token string
}

type sessionKey struct{}

func sessionFrom(ctx context.Context) (session, bool) {
	s, ok := ctx.Value(sessionKey{}).(session)
	return s, ok
}

// auditInfo lets a handler name the audit target when it is not a path
// value (e.g. the container name in a create body).
type auditInfo struct{ target string }

type auditKey struct{}

// setAuditTarget sets the audit target for the current request.
func setAuditTarget(r *http.Request, target string) {
	if ai, ok := r.Context().Value(auditKey{}).(*auditInfo); ok {
		ai.target = target
	}
}

// clientIP returns the host part of the peer address. No proxy headers are
// trusted: the daemon is reached directly.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// protected requires a valid session.
func (s *Server) protected(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.checkSession(w, r)
		if !ok {
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	}
}

func (s *Server) checkSession(w http.ResponseWriter, r *http.Request) (session, bool) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || s.auth == nil {
		s.writeError(w, r, errUnauthorized)
		return session{}, false
	}
	u, err := s.auth.Session(r.Context(), c.Value)
	switch {
	case errors.Is(err, auth.ErrNoSession):
		s.writeError(w, r, errUnauthorized)
		return session{}, false
	case err != nil:
		s.writeError(w, r, err)
		return session{}, false
	}
	return session{user: u, token: c.Value}, true
}

// mutating wraps POST/PATCH/PUT/DELETE endpoints that need a session: CSRF
// header, then session, then the handler, then an audit entry.
func (s *Server) mutating(action string, h http.HandlerFunc) http.HandlerFunc {
	return s.csrf(s.protected(s.audited(action, h)))
}

// csrf requires the CSRF header (SPEC §12).
func (s *Server) csrf(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(CSRFHeader) != "1" {
			s.writeError(w, r, errCSRF)
			return
		}
		h(w, r)
	}
}

// audited records one audit entry after h ran. The target defaults to the
// {name} path value.
func (s *Server) audited(action string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ai := &auditInfo{target: r.PathValue("name")}
		sw := &statusWriter{ResponseWriter: w}
		h(sw, r.WithContext(context.WithValue(r.Context(), auditKey{}, ai)))
		username := ""
		if sess, ok := sessionFrom(r.Context()); ok {
			username = sess.user.Username
		}
		s.recordAudit(r, username, action, ai.target, sw.status)
	}
}

func (s *Server) recordAudit(r *http.Request, username, action, target string, status int) {
	if s.audit == nil {
		return
	}
	e := audit.Entry{Username: username, Action: action, Target: target, Remote: clientIP(r),
		RequestID: requestIDFrom(r.Context()), Status: status}
	// The request context may already be cancelled (client went away); the
	// entry must still be written.
	if err := s.audit.Record(context.WithoutCancel(r.Context()), e); err != nil {
		s.log.ErrorContext(r.Context(), "audit write failed", slog.String("request_id", e.RequestID),
			slog.String("action", action), slog.String("error", err.Error()))
	}
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: token, Path: "/",
		MaxAge:   int(auth.AbsoluteTimeout / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
}

// rateLimited answers 429 if the client IP has too many recent failures.
func (s *Server) rateLimited(w http.ResponseWriter, r *http.Request) bool {
	retry, ok := s.limiter.Allow(clientIP(r))
	if ok {
		return false
	}
	secs := max(int(retry.Round(time.Second)/time.Second), 1)
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	s.writeError(w, r, &apiError{http.StatusTooManyRequests, "rate_limited",
		"Too many failed attempts; try again in " + strconv.Itoa(secs) + " seconds"})
	return true
}

type userResponse struct {
	User auth.User `json:"user"`
}

type setupStatusResponse struct {
	Needed bool `json:"needed"`
}

// handleSetupStatus serves GET /api/v1/setup.
func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	needed, err := s.auth.SetupNeeded(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, setupStatusResponse{Needed: needed})
}

type setupRequest struct {
	Token    string `json:"token"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// handleSetup serves POST /api/v1/setup: creates the admin and logs in.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if s.rateLimited(w, r) {
		return
	}
	var req setupRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	name, err := core.ParseUsername(req.Username)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	u, token, err := s.auth.Setup(r.Context(), req.Token, name, req.Password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidSetupToken) {
			s.limiter.Fail(clientIP(r))
			s.recordAudit(r, "", "auth.setup_failed", "", http.StatusForbidden)
		}
		s.writeError(w, r, err)
		return
	}
	s.limiter.Success(clientIP(r))
	s.setSessionCookie(w, token)
	s.recordAudit(r, u.Username, "auth.setup", u.Username, http.StatusCreated)
	s.log.InfoContext(r.Context(), "first-run setup done", slog.String("username", u.Username))
	s.writeJSON(w, http.StatusCreated, userResponse{User: u})
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// handleLogin serves POST /api/v1/auth/login.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.rateLimited(w, r) {
		return
	}
	var req loginRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	u, token, err := s.auth.Login(r.Context(), req.Username, req.Password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			s.limiter.Fail(clientIP(r))
			// Only a well-formed name is recorded, so the audit log never
			// holds a password typed into the username field by mistake.
			attempted := ""
			if n, perr := core.ParseUsername(req.Username); perr == nil {
				attempted = n.String()
			}
			s.recordAudit(r, attempted, "auth.login_failed", "", http.StatusUnauthorized)
		}
		s.writeError(w, r, err)
		return
	}
	s.limiter.Success(clientIP(r))
	s.setSessionCookie(w, token)
	s.recordAudit(r, u.Username, "auth.login", "", http.StatusOK)
	s.writeJSON(w, http.StatusOK, userResponse{User: u})
}

// handleLogout serves POST /api/v1/auth/logout.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if err := s.auth.Logout(r.Context(), sess.token); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// handleMe serves GET /api/v1/auth/me.
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	s.writeJSON(w, http.StatusOK, userResponse{User: sess.user})
}

type passwordRequest struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// handlePassword serves POST /api/v1/auth/password. Other sessions end.
func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	var req passwordRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	err := s.auth.ChangePassword(r.Context(), sess.user.ID, req.Current, req.New, sess.token)
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		s.writeError(w, r, errWrongPassword)
	case err != nil:
		s.writeError(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
