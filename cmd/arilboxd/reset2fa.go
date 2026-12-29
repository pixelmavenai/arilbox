package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/pixelmavenai/arilbox/internal/audit"
	"github.com/pixelmavenai/arilbox/internal/auth"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
)

// runReset2FA turns two-factor authentication off for every user, for an
// admin who lost both the authenticator and the recovery codes. Only root
// can read the database, so only root can do this; it works while the
// daemon runs (SQLite WAL, busy timeout) and is written to the audit log.
func runReset2FA(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("arilboxd reset-2fa", flag.ContinueOnError)
	fs.SetOutput(out)
	configPath := fs.String("config", defaultConfigPath, "path to config.toml")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("reset-2fa takes no arguments, got %q", fs.Args())
	}
	cfg, err := core.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	conn, err := db.Open(ctx, filepath.Join(cfg.Paths.DataDir, "arilbox.db"))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	n, err := auth.ResetTOTP(ctx, conn)
	if err != nil {
		return err
	}
	if err := audit.New(conn, nil).Record(ctx, audit.Entry{Action: "auth.totp_reset", Remote: "local", Status: 200}); err != nil {
		return err
	}
	if n == 0 {
		_, _ = fmt.Fprintln(out, "Two-factor authentication was not on for any user.")
		return nil
	}
	_, _ = fmt.Fprintln(out, "Two-factor authentication is off. Log in with the password, then set it up again under Settings.")
	return nil
}
