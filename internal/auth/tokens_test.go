package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func adminID(t *testing.T, s *Service) int64 {
	t.Helper()
	u, err := s.Session(context.Background(), setUp(t, s))
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func TestTokenLifecycle(t *testing.T) {
	s, c := newService(t)
	ctx := context.Background()
	uid := adminID(t, s)

	exp := c.now().Add(48 * time.Hour)
	tok, secret, err := s.CreateToken(ctx, uid, "ci", &exp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, TokenPrefix) || len(secret) != len(TokenPrefix)+43 {
		t.Errorf("secret %q has the wrong form", secret)
	}
	if tok.Name != "ci" || tok.ExpiresAt == nil || !tok.ExpiresAt.Equal(exp) || tok.LastUsedAt != nil {
		t.Errorf("token = %+v", tok)
	}
	// The secret is not stored.
	var stored int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE token_hash = ? OR name = ?`, secret, secret).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("secret found in the database (%d, %v)", stored, err)
	}

	u, got, err := s.TokenUser(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "admin" || got.ID != tok.ID || got.LastUsedAt == nil {
		t.Errorf("TokenUser = %+v, %+v", u, got)
	}
	list, err := s.Tokens(ctx, uid)
	if err != nil || len(list) != 1 || list[0].LastUsedAt == nil || list[0].Expired {
		t.Fatalf("Tokens = %+v, %v", list, err)
	}

	// Expiry.
	c.add(49 * time.Hour)
	if _, _, err := s.TokenUser(ctx, secret); !errors.Is(err, ErrNoToken) {
		t.Errorf("expired token: %v", err)
	}
	if list, _ := s.Tokens(ctx, uid); !list[0].Expired {
		t.Error("expired token not marked expired")
	}

	// Revocation.
	if err := s.DeleteToken(ctx, uid, tok.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteToken(ctx, uid, tok.ID); !errors.Is(err, ErrTokenNotFound) {
		t.Errorf("second delete: %v", err)
	}
	if list, _ := s.Tokens(ctx, uid); len(list) != 0 {
		t.Errorf("tokens after delete: %+v", list)
	}
}

func TestTokenNeverExpiresAndRevoke(t *testing.T) {
	s, c := newService(t)
	ctx := context.Background()
	uid := adminID(t, s)
	tok, secret, err := s.CreateToken(ctx, uid, "backup script", nil)
	if err != nil {
		t.Fatal(err)
	}
	c.add(400 * 24 * time.Hour)
	if _, _, err := s.TokenUser(ctx, secret); err != nil {
		t.Fatalf("token without expiry: %v", err)
	}
	if err := s.DeleteToken(ctx, uid, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TokenUser(ctx, secret); !errors.Is(err, ErrNoToken) {
		t.Errorf("revoked token: %v", err)
	}
}

func TestCreateTokenRejects(t *testing.T) {
	s, c := newService(t)
	ctx := context.Background()
	uid := adminID(t, s)
	past := c.now().Add(-time.Minute)
	for name, tc := range map[string]struct {
		name string
		exp  *time.Time
		want error
	}{
		"empty name":    {"", nil, ErrInvalidToken},
		"long name":     {strings.Repeat("x", 65), nil, ErrInvalidToken},
		"control char":  {"ci\tjob", nil, ErrInvalidToken},
		"padded name":   {" ci", nil, ErrInvalidToken},
		"expired":       {"old", &past, ErrInvalidToken},
		"duplicate":     {"dup", nil, ErrTokenExists},
		"unicode is ok": {"Sicherung ✓", nil, nil},
	} {
		if tc.want == ErrTokenExists {
			if _, _, err := s.CreateToken(ctx, uid, tc.name, nil); err != nil {
				t.Fatal(err)
			}
		}
		_, _, err := s.CreateToken(ctx, uid, tc.name, tc.exp)
		if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("%s: error = %v, want %v", name, err, tc.want)
		}
	}
}

func TestTooManyTokens(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	uid := adminID(t, s)
	for i := range MaxTokens {
		if _, _, err := s.CreateToken(ctx, uid, "t"+string(rune('A'+i%26))+string(rune('a'+i/26)), nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.CreateToken(ctx, uid, "one more", nil); !errors.Is(err, ErrTooManyTokens) {
		t.Errorf("error = %v", err)
	}
}

func TestTokenUserRejectsMalformed(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	session := setUp(t, s)
	for _, secret := range []string{"", "arb_", "arb_unknown", session, TokenPrefix + strings.Repeat("a", 200)} {
		if _, _, err := s.TokenUser(ctx, secret); !errors.Is(err, ErrNoToken) {
			t.Errorf("TokenUser(%q) = %v", secret, err)
		}
	}
}
