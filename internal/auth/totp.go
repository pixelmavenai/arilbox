package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // RFC 6238 TOTP is HMAC-SHA1; every authenticator app expects it
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pixelmavenai/arilbox/internal/db"
)

// Two-factor errors.
var (
	ErrTOTPRequired    = errors.New("a two-factor code is required")
	ErrInvalidCode     = errors.New("the two-factor code is wrong or was already used")
	ErrTOTPEnabled     = errors.New("two-factor authentication is already on")
	ErrTOTPNotEnabled  = errors.New("two-factor authentication is off")
	ErrTOTPNoSetup     = errors.New("start two-factor setup first")
	ErrTOTPUnavailable = errors.New("two-factor authentication is not available (no secret key)")
)

// TOTP parameters (RFC 6238 defaults, which every authenticator app supports).
const (
	totpPeriod  = 30 // seconds
	totpDigits  = 6
	totpSkew    = 1 // accepted steps before and after the current one
	secretBytes = 20
	// RecoveryCodes is how many one-time recovery codes a user gets.
	RecoveryCodes = 10
	// totpScope is the sealing scope of TOTP secrets.
	totpScope = "auth.totp"
	issuer    = "Arilbox"
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// totpCode returns the code for a time step (RFC 4226 HOTP, RFC 6238).
func totpCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", totpDigits, v%1_000_000)
}

func totpStep(t time.Time) int64 { return t.Unix() / totpPeriod }

// matchTOTP returns the step a code belongs to (current ±totpSkew, after
// lastStep), or ok=false.
func matchTOTP(secret []byte, code string, now time.Time, lastStep int64) (int64, bool) {
	if len(code) != totpDigits {
		return 0, false
	}
	cur := totpStep(now)
	for d := int64(-totpSkew); d <= totpSkew; d++ {
		step := cur + d
		if step <= lastStep {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, step)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// normalizeCode removes spaces and dashes and lower-cases a typed code.
func normalizeCode(code string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "", "\t", "").Replace(code))
}

// TOTPStatus is the user's two-factor state.
type TOTPStatus struct {
	Enabled           bool `json:"enabled"`
	RecoveryCodesLeft int  `json:"recovery_codes_left"`
}

// TOTPSetup is what an authenticator app needs: the base32 secret and the
// otpauth:// URI (also shown as a QR code).
type TOTPSetup struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
}

func (s *Service) sealName(userID int64) string { return strconv.FormatInt(userID, 10) }

// TOTPStatus reports whether 2FA is on and how many recovery codes are left.
func (s *Service) TOTPStatus(ctx context.Context, userID int64) (TOTPStatus, error) {
	var (
		st     TOTPStatus
		secret sql.NullString
	)
	if err := s.db.QueryRowContext(ctx, `SELECT totp_secret, (SELECT COUNT(*) FROM recovery_codes WHERE user_id = ? AND used_at IS NULL) FROM users WHERE id = ?`,
		userID, userID).Scan(&secret, &st.RecoveryCodesLeft); err != nil {
		return TOTPStatus{}, fmt.Errorf("read 2FA state: %w", err)
	}
	st.Enabled = secret.Valid
	return st, nil
}

// BeginTOTP creates a new secret for the user and keeps it pending until
// EnableTOTP confirms a code from it. Calling it again replaces the pending
// secret.
func (s *Service) BeginTOTP(ctx context.Context, userID int64, label string) (TOTPSetup, error) {
	if s.sealer == nil {
		return TOTPSetup{}, ErrTOTPUnavailable
	}
	st, err := s.TOTPStatus(ctx, userID)
	if err != nil {
		return TOTPSetup{}, err
	}
	if st.Enabled {
		return TOTPSetup{}, ErrTOTPEnabled
	}
	raw := make([]byte, secretBytes)
	_, _ = rand.Read(raw)
	secret := b32.EncodeToString(raw)
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET totp_pending = ? WHERE id = ?`,
		s.sealer.Seal(totpScope, s.sealName(userID), secret), userID); err != nil {
		return TOTPSetup{}, fmt.Errorf("store pending 2FA secret: %w", err)
	}
	return TOTPSetup{Secret: secret, URI: otpauthURI(secret, label)}, nil
}

// otpauthURI is the Key Uri Format understood by authenticator apps.
func otpauthURI(secret, label string) string {
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", strconv.Itoa(totpDigits))
	q.Set("period", strconv.Itoa(totpPeriod))
	return "otpauth://totp/" + url.PathEscape(issuer+":"+label) + "?" + q.Encode()
}

// EnableTOTP turns 2FA on if code matches the pending secret. It returns
// new recovery codes (shown once) and ends the user's other sessions, as a
// password change does. keepToken is the caller's session.
func (s *Service) EnableTOTP(ctx context.Context, userID int64, code, keepToken string) ([]string, error) {
	if s.sealer == nil {
		return nil, ErrTOTPUnavailable
	}
	var pending, current sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT totp_pending, totp_secret FROM users WHERE id = ?`, userID).Scan(&pending, &current); err != nil {
		return nil, fmt.Errorf("read 2FA state: %w", err)
	}
	if current.Valid {
		return nil, ErrTOTPEnabled
	}
	if !pending.Valid {
		return nil, ErrTOTPNoSetup
	}
	secret, err := s.openSecret(userID, pending.String)
	if err != nil {
		return nil, err
	}
	step, ok := matchTOTP(secret, normalizeCode(code), s.now(), 0)
	if !ok {
		return nil, ErrInvalidCode
	}
	codes := newRecoveryCodes()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin enable 2FA: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret = totp_pending, totp_pending = NULL, totp_last_step = ?, updated_at = ? WHERE id = ?`,
		step, db.FormatTime(s.now()), userID); err != nil {
		return nil, fmt.Errorf("enable 2FA: %w", err)
	}
	if err := replaceRecoveryCodes(ctx, tx, userID, codes); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, userID, hashToken(keepToken)); err != nil {
		return nil, fmt.Errorf("end other sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit enable 2FA: %w", err)
	}
	return codes, nil
}

// DisableTOTP turns 2FA off after checking the password and a current code
// or an unused recovery code.
func (s *Service) DisableTOTP(ctx context.Context, userID int64, password, code string) error {
	if err := s.checkPassword(ctx, userID, password); err != nil {
		return err
	}
	if err := s.checkSecondFactor(ctx, userID, code); err != nil {
		return err
	}
	return s.clearTOTP(ctx, userID)
}

// RegenerateRecoveryCodes replaces the user's recovery codes after checking
// a current code (a recovery code is not accepted here).
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, userID int64, code string) ([]string, error) {
	secret, lastStep, err := s.totpSecret(ctx, userID)
	if err != nil {
		return nil, err
	}
	step, ok := matchTOTP(secret, normalizeCode(code), s.now(), lastStep)
	if !ok {
		return nil, ErrInvalidCode
	}
	if !s.claimStep(ctx, userID, step) {
		return nil, ErrInvalidCode
	}
	codes := newRecoveryCodes()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin recovery codes: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := replaceRecoveryCodes(ctx, tx, userID, codes); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit recovery codes: %w", err)
	}
	return codes, nil
}

// ResetTOTP turns 2FA off for every user without any check. It is for the
// root-only "arilboxd reset-2fa" command, for an admin who lost both the
// authenticator and the recovery codes.
func ResetTOTP(ctx context.Context, conn *sql.DB) (int64, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin reset 2FA: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret = NULL, totp_pending = NULL, totp_last_step = 0 WHERE totp_secret IS NOT NULL OR totp_pending IS NOT NULL`)
	if err != nil {
		return 0, fmt.Errorf("reset 2FA: %w", err)
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes`); err != nil {
		return 0, fmt.Errorf("delete recovery codes: %w", err)
	}
	return n, tx.Commit()
}

func (s *Service) clearTOTP(ctx context.Context, userID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin disable 2FA: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret = NULL, totp_pending = NULL, totp_last_step = 0, updated_at = ? WHERE id = ?`,
		db.FormatTime(s.now()), userID); err != nil {
		return fmt.Errorf("disable 2FA: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete recovery codes: %w", err)
	}
	return tx.Commit()
}

// checkSecondFactor accepts a current TOTP code (not seen before) or an
// unused recovery code, and uses it up.
func (s *Service) checkSecondFactor(ctx context.Context, userID int64, code string) error {
	secret, lastStep, err := s.totpSecret(ctx, userID)
	if err != nil {
		return err
	}
	c := normalizeCode(code)
	if step, ok := matchTOTP(secret, c, s.now(), lastStep); ok {
		if s.claimStep(ctx, userID, step) {
			return nil
		}
		return ErrInvalidCode
	}
	if len(c) == recoveryLen {
		res, err := s.db.ExecContext(ctx, `UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND code_hash = ? AND used_at IS NULL`,
			db.FormatTime(s.now()), userID, hashToken(c))
		if err != nil {
			return fmt.Errorf("use recovery code: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return nil
		}
	}
	return ErrInvalidCode
}

// claimStep records step as used; false if it (or a later one) was used
// already, which makes concurrent use of one code fail for all but one.
func (s *Service) claimStep(ctx context.Context, userID, step int64) bool {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?`, step, userID, step)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

func (s *Service) totpSecret(ctx context.Context, userID int64) ([]byte, int64, error) {
	var (
		sealed   sql.NullString
		lastStep int64
	)
	if err := s.db.QueryRowContext(ctx, `SELECT totp_secret, totp_last_step FROM users WHERE id = ?`, userID).Scan(&sealed, &lastStep); err != nil {
		return nil, 0, fmt.Errorf("read 2FA state: %w", err)
	}
	if !sealed.Valid {
		return nil, 0, ErrTOTPNotEnabled
	}
	secret, err := s.openSecret(userID, sealed.String)
	return secret, lastStep, err
}

func (s *Service) openSecret(userID int64, sealed string) ([]byte, error) {
	if s.sealer == nil {
		return nil, ErrTOTPUnavailable
	}
	b, err := s.sealer.Open(totpScope, s.sealName(userID), sealed)
	if err != nil {
		return nil, fmt.Errorf("open 2FA secret: %w", err)
	}
	raw, err := b32.DecodeString(b)
	if err != nil {
		return nil, fmt.Errorf("decode 2FA secret: %w", err)
	}
	return raw, nil
}

func (s *Service) checkPassword(ctx context.Context, userID int64, password string) error {
	var hash string
	if err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&hash); err != nil {
		return fmt.Errorf("look up user: %w", err)
	}
	ok, err := VerifyPassword(hash, password)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalidCredentials
	}
	return nil
}

// recoveryLen is the length of a normalized recovery code: 10 base32
// characters, 50 random bits, shown as "xxxxx-xxxxx".
const recoveryLen = 10

var recoveryEnc = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func newRecoveryCodes() []string {
	out := make([]string, RecoveryCodes)
	for i := range out {
		var b [7]byte
		_, _ = rand.Read(b[:])
		c := recoveryEnc.EncodeToString(b[:])[:recoveryLen]
		out[i] = c[:5] + "-" + c[5:]
	}
	return out
}

func replaceRecoveryCodes(ctx context.Context, tx *sql.Tx, userID int64, codes []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete recovery codes: %w", err)
	}
	for _, c := range codes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?)`, userID, hashToken(normalizeCode(c))); err != nil {
			return fmt.Errorf("store recovery code: %w", err)
		}
	}
	return nil
}
