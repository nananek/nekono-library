package config

import (
	"testing"

	"github.com/nananek/nekono-library/server/internal/auth"
)

func TestLoadRequiresAuthSettings(t *testing.T) {
	t.Setenv("LIBRARY_USERNAME", "")
	t.Setenv("LIBRARY_PASSWORD_HASH", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected error without credentials")
	}
}

func TestLoadValidAndDefaults(t *testing.T) {
	hash, err := auth.HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIBRARY_USERNAME", "owner")
	t.Setenv("LIBRARY_PASSWORD_HASH", hash)
	t.Setenv("LIBRARY_RP_ID", "")
	t.Setenv("LIBRARY_ORIGIN", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RPID != "localhost" || cfg.Origin != "https://localhost" {
		t.Fatalf("defaults rpid=%q origin=%q", cfg.RPID, cfg.Origin)
	}
	if cfg.ListenUDS != "/run/library/app.sock" {
		t.Fatalf("listen=%q", cfg.ListenUDS)
	}
}

func TestLoadRejectsNonArgon2idHash(t *testing.T) {
	t.Setenv("LIBRARY_USERNAME", "owner")
	t.Setenv("LIBRARY_PASSWORD_HASH", "plaintext")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for non-argon2id hash")
	}
}

func TestLoadRejectsPlaceholderPHC(t *testing.T) {
	t.Setenv("LIBRARY_USERNAME", "owner")
	t.Setenv("LIBRARY_PASSWORD_HASH", "$argon2id$v=19$m=65536,t=3,p=4$replace$replace")
	if _, err := Load(); err == nil {
		t.Fatal("expected placeholder PHC to be rejected")
	}
}
