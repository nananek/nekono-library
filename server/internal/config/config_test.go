package config

import (
	"testing"
)

func TestLoadRequiresAuthSettings(t *testing.T) {
	t.Setenv("LIBRARY_USERNAME", "")
	t.Setenv("LIBRARY_PASSWORD_HASH", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected error without credentials")
	}
}

func TestLoadValidAndDefaults(t *testing.T) {
	t.Setenv("LIBRARY_USERNAME", "owner")
	t.Setenv("LIBRARY_PASSWORD_HASH", "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA")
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
