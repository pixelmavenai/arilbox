package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/secrets"
)

// Errors returned by Service.
var (
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrNoSession          = errors.New("no valid session")
	ErrSetupNotNeeded     = errors.New("setup is already done")
	ErrInvalidSetupToken  = errors.New("invalid setup token")
)

// Session lifetimes (SPEC §12).
const (
	IdleTimeout     = 8 * time.Hour
	AbsoluteTimeout = 7 * 24 * time.Hour
	// touchInterval limits last_seen writes to one per minute per session.
	touchInterval = time.Minute
)

// User is an account. v1 has exactly one (the admin).
type User struct {
	ID        int64     `json:"-"`
	Username  string    `json:"username"`
	CreatedAt time.Time `json:"created_at"`
}

// Options configures a Service.
type Options struct {
	Params Params           // argon2id cost; zero means DefaultParams
	Now    func() time.Time // nil means time.Now
	// Sealer encrypts TOTP secrets; nil turns two-factor setup off.
	Sealer *secrets.Sealer
}

// Service manages users, sessions and the first-run setup token.
type Service struct {
	db     *sql.DB
	params Params
	now    func() time.Time
	sealer *secrets.Sealer

	mu         sync.Mutex
	setupToken string // non-empty while setup is needed; memory only

	dummyOnce sync.Once
	dummyHash string // verified for unknown usernames so timing does not reveal them
}

// New returns a Service. If no user exists yet it creates a setup token,
// readable with SetupToken.
func New(ctx context.Context, conn *sql.DB, opts Options) (*Service, error) {
	if opts.Params == (Params{}) {
		opts.Params = DefaultParams()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Service{db: conn, params: opts.Params, now: opts.Now, sealer: opts.Sealer}
	needed, err := s.SetupNeeded(ctx)
	if err != nil {
		return nil, err
	}
	if needed {
		s.setupToken = randomToken()
	}
	return s, nil
}

// randomToken returns 256 random bits, base64url without padding.
func randomToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails on Linux (Go 1.24+)
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SetupNeeded reports whether no user exists yet.
func (s *Service) SetupNeeded(ctx context.Context) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return false, fmt.Errorf("count users: %w", err)
	}
	return n == 0, nil
}

// SetupToken returns the one-time setup token, or "" once setup is done.
func (s *Service) SetupToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setupToken
}

// Setup creates the admin user if the token matches and no user exists, and
// returns a new session token. The setup token is consumed on success; the
// mutex and the transaction make concurrent setups create at most one user.
func (s *Service) Setup(ctx context.Context, token string, username core.Username, password string) (User, string, error) {
	if username.IsZero() {
		return User{}, "", fmt.Errorf("%w: username is required", core.ErrInvalidName)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setupToken == "" {
		return User{}, "", ErrSetupNotNeeded
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.setupToken)) != 1 {
		return User{}, "", ErrInvalidSetupToken
	}
	if err := ValidatePassword(password); err != nil {
		return User{}, "", err
	}
	hash, err := HashPassword(password, s.params)
	if err != nil {
		return User{}, "", err
	}
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, "", fmt.Errorf("begin setup: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return User{}, "", fmt.Errorf("count users: %w", err)
	}
	if n > 0 {
		s.setupToken = ""
		return User{}, "", ErrSetupNotNeeded
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO users (username, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		username.String(), hash, db.FormatTime(now), db.FormatTime(now))
	if err != nil {
		return User{}, "", fmt.Errorf("create user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return User{}, "", fmt.Errorf("create user: %w", err)
	}
	sessionToken, err := insertSession(ctx, tx, id, now)
	if err != nil {
		return User{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return User{}, "", fmt.Errorf("commit setup: %w", err)
	}
	s.setupToken = ""
	return User{ID: id, Username: username.String(), CreatedAt: now.UTC()}, sessionToken, nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertSession(ctx context.Context, x execer, userID int64, now time.Time) (string, error) {
	token := randomToken()
	if _, err := x.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, created_at, last_seen_at) VALUES (?, ?, ?, ?)`,
		hashToken(token), userID, db.FormatTime(now), db.FormatTime(now)); err != nil {
		return "", fmt.Errorf("create session: %w", err)
	}
	return token, nil
}

// Login checks the credentials and returns a new session token. Unknown
// users and wrong passwords give the same error after the same work. With
// two-factor authentication on, a correct password without code is
// ErrTOTPRequired and a wrong or reused code ErrInvalidCode; code may be a
// current TOTP code or an unused recovery code.
func (s *Service) Login(ctx context.Context, username, password, code string) (User, string, error) {
	var (
		u       User
		hash    string
		created string
		totp    sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `SELECT id, username, password_hash, created_at, totp_secret FROM users WHERE username = ?`, username).
		Scan(&u.ID, &u.Username, &hash, &created, &totp)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, _ = VerifyPassword(s.dummy(), password)
		return User{}, "", ErrInvalidCredentials
	case err != nil:
		return User{}, "", fmt.Errorf("look up user: %w", err)
	}
	ok, err := VerifyPassword(hash, password)
	if err != nil {
		return User{}, "", fmt.Errorf("user %s: %w", u.Username, err)
	}
	if !ok {
		return User{}, "", ErrInvalidCredentials
	}
	if totp.Valid {
		if strings.TrimSpace(code) == "" {
			return User{}, "", ErrTOTPRequired
		}
		if err := s.checkSecondFactor(ctx, u.ID, code); err != nil {
			return User{}, "", err
		}
	}
	if u.CreatedAt, err = db.ParseTime(created); err != nil {
		return User{}, "", err
	}
	now := s.now()
	if err := s.pruneSessions(ctx, now); err != nil {
		return User{}, "", err
	}
	token, err := insertSession(ctx, s.db, u.ID, now)
	if err != nil {
		return User{}, "", err
	}
	return u, token, nil
}

func (s *Service) dummy() string {
	s.dummyOnce.Do(func() {
		s.dummyHash, _ = HashPassword(randomToken(), s.params)
	})
	return s.dummyHash
}

// Session returns the user of a valid session token and refreshes its idle
// timer. Expired sessions are deleted. An unknown or expired token is
// ErrNoSession.
func (s *Service) Session(ctx context.Context, token string) (User, error) {
	if token == "" || len(token) > 128 {
		return User{}, ErrNoSession
	}
	th := hashToken(token)
	var (
		u                         User
		created, seen, userCreate string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.created_at, s.created_at, s.last_seen_at
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?`, th).
		Scan(&u.ID, &u.Username, &userCreate, &created, &seen)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return User{}, ErrNoSession
	case err != nil:
		return User{}, fmt.Errorf("look up session: %w", err)
	}
	createdAt, err1 := db.ParseTime(created)
	seenAt, err2 := db.ParseTime(seen)
	uc, err3 := db.ParseTime(userCreate)
	if err := errors.Join(err1, err2, err3); err != nil {
		return User{}, err
	}
	u.CreatedAt = uc
	now := s.now()
	if now.Sub(seenAt) >= IdleTimeout || now.Sub(createdAt) >= AbsoluteTimeout {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, th); err != nil {
			return User{}, fmt.Errorf("delete expired session: %w", err)
		}
		return User{}, ErrNoSession
	}
	if now.Sub(seenAt) >= touchInterval {
		if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE token_hash = ?`,
			db.FormatTime(now), th); err != nil {
			return User{}, fmt.Errorf("touch session: %w", err)
		}
	}
	return u, nil
}

// Logout deletes the session. An unknown token is not an error.
func (s *Service) Logout(ctx context.Context, token string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(token)); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// ChangePassword sets a new password after checking the current one, and
// ends every other session of the user. keepToken is the caller's session.
func (s *Service) ChangePassword(ctx context.Context, userID int64, current, newPassword, keepToken string) error {
	var hash string
	if err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&hash); err != nil {
		return fmt.Errorf("look up user: %w", err)
	}
	ok, err := VerifyPassword(hash, current)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalidCredentials
	}
	if err := ValidatePassword(newPassword); err != nil {
		return err
	}
	newHash, err := HashPassword(newPassword, s.params)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin password change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`,
		newHash, db.FormatTime(s.now()), userID); err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`,
		userID, hashToken(keepToken)); err != nil {
		return fmt.Errorf("end other sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit password change: %w", err)
	}
	return nil
}

// pruneSessions deletes sessions past either timeout. Stored times are
// fixed-width (db.TimeFormat), so text comparison is time comparison.
func (s *Service) pruneSessions(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE last_seen_at <= ? OR created_at <= ?`,
		db.FormatTime(now.Add(-IdleTimeout)), db.FormatTime(now.Add(-AbsoluteTimeout))); err != nil {
		return fmt.Errorf("prune sessions: %w", err)
	}
	return nil
}
