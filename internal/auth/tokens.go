package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pixelmavenai/arilbox/internal/db"
)

// API token errors.
var (
	ErrNoToken          = errors.New("no valid API token")
	ErrTokenNotFound    = errors.New("API token not found")
	ErrTokenExists      = errors.New("an API token with this name exists")
	ErrInvalidToken     = errors.New("invalid API token request")
	ErrTooManyTokens    = errors.New("too many API tokens")
	errTokenNameInvalid = fmt.Errorf("%w: the name must be 1-64 characters without control characters", ErrInvalidToken)
)

// TokenPrefix starts every API token, so leaked tokens are easy to find
// (e.g. by secret scanners) and to tell apart from session cookies.
const TokenPrefix = "arb_"

// MaxTokens is the most API tokens one user may have.
const MaxTokens = 50

// Token is an API token's metadata; the secret itself is never stored.
type Token struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at"`   // nil: never
	LastUsedAt *time.Time `json:"last_used_at"` // nil: never used
	Expired    bool       `json:"expired"`
}

// ValidateTokenName checks a token's display name.
func ValidateTokenName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > 64 || !utf8.ValidString(name) ||
		strings.ContainsFunc(name, unicode.IsControl) || strings.TrimSpace(name) != name {
		return errTokenNameInvalid
	}
	return nil
}

// CreateToken adds an API token for the user and returns it with its secret,
// which is not stored and cannot be shown again. expires may be nil (never);
// otherwise it must be in the future.
func (s *Service) CreateToken(ctx context.Context, userID int64, name string, expires *time.Time) (Token, string, error) {
	if err := ValidateTokenName(name); err != nil {
		return Token{}, "", err
	}
	now := s.now()
	if expires != nil && !expires.After(now) {
		return Token{}, "", fmt.Errorf("%w: the expiry date must be in the future", ErrInvalidToken)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Token{}, "", fmt.Errorf("begin create token: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var n, same int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE name = ?) FROM api_tokens WHERE user_id = ?`,
		name, userID).Scan(&n, &same); err != nil {
		return Token{}, "", fmt.Errorf("count tokens: %w", err)
	}
	if same > 0 {
		return Token{}, "", ErrTokenExists
	}
	if n >= MaxTokens {
		return Token{}, "", fmt.Errorf("%w: at most %d; delete one first", ErrTooManyTokens, MaxTokens)
	}
	secret := TokenPrefix + randomToken()
	var exp any
	if expires != nil {
		exp = db.FormatTime(*expires)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO api_tokens (user_id, name, token_hash, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
		userID, name, hashToken(secret), db.FormatTime(now), exp)
	if err != nil {
		return Token{}, "", fmt.Errorf("create token: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Token{}, "", fmt.Errorf("create token: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Token{}, "", fmt.Errorf("commit token: %w", err)
	}
	t := Token{ID: id, Name: name, CreatedAt: now.UTC()}
	if expires != nil {
		e := expires.UTC()
		t.ExpiresAt = &e
	}
	return t, secret, nil
}

// Tokens lists the user's API tokens, oldest first.
func (s *Service) Tokens(ctx context.Context, userID int64) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at, expires_at, last_used_at FROM api_tokens WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	now := s.now()
	out := []Token{}
	for rows.Next() {
		var (
			t        Token
			created  string
			exp, use sql.NullString
		)
		if err := rows.Scan(&t.ID, &t.Name, &created, &exp, &use); err != nil {
			return nil, fmt.Errorf("scan token: %w", err)
		}
		if t.CreatedAt, err = db.ParseTime(created); err != nil {
			return nil, err
		}
		if t.ExpiresAt, err = parseNullTime(exp); err != nil {
			return nil, err
		}
		if t.LastUsedAt, err = parseNullTime(use); err != nil {
			return nil, err
		}
		t.Expired = t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteToken revokes one of the user's API tokens.
func (s *Service) DeleteToken(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("delete token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTokenNotFound
	}
	return nil
}

// TokenUser returns the user and token for an API token secret and records
// its use (at most once a minute). Unknown, malformed and expired tokens are
// ErrNoToken.
func (s *Service) TokenUser(ctx context.Context, secret string) (User, Token, error) {
	if !strings.HasPrefix(secret, TokenPrefix) || len(secret) > 128 {
		return User{}, Token{}, ErrNoToken
	}
	th := hashToken(secret)
	var (
		u                    User
		t                    Token
		userCreated, created string
		exp, use             sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.created_at, t.id, t.name, t.created_at, t.expires_at, t.last_used_at
		FROM api_tokens t JOIN users u ON u.id = t.user_id WHERE t.token_hash = ?`, th).
		Scan(&u.ID, &u.Username, &userCreated, &t.ID, &t.Name, &created, &exp, &use)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return User{}, Token{}, ErrNoToken
	case err != nil:
		return User{}, Token{}, fmt.Errorf("look up token: %w", err)
	}
	var err1, err2, err3, err4 error
	u.CreatedAt, err1 = db.ParseTime(userCreated)
	t.CreatedAt, err2 = db.ParseTime(created)
	t.ExpiresAt, err3 = parseNullTime(exp)
	t.LastUsedAt, err4 = parseNullTime(use)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return User{}, Token{}, err
	}
	now := s.now()
	if t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
		return User{}, Token{}, ErrNoToken
	}
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) >= touchInterval {
		if _, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, db.FormatTime(now), t.ID); err != nil {
			return User{}, Token{}, fmt.Errorf("touch token: %w", err)
		}
		n := now.UTC()
		t.LastUsedAt = &n
	}
	return u, t, nil
}

func parseNullTime(v sql.NullString) (*time.Time, error) {
	if !v.Valid {
		return nil, nil
	}
	t, err := db.ParseTime(v.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}
