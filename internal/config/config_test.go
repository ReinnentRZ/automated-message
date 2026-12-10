package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadFailFastOnMissingKeyOrQRIS(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("QRIS_IMAGE_PATH", filepath.Join(t.TempDir(), "missing-qris.jpg"))
	if _, err := Load(); err == nil {
		t.Fatalf("expected error when GEMINI_API_KEY is empty")
	}

	t.Setenv("GEMINI_API_KEY", "test-key")
	if _, err := Load(); err == nil {
		t.Fatalf("expected error when QRIS_IMAGE_PATH does not exist")
	}

	qrisPath := filepath.Join(t.TempDir(), "qris.jpg")
	if err := os.WriteFile(qrisPath, []byte("qris"), 0o644); err != nil {
		t.Fatalf("write temp qris: %v", err)
	}
	t.Setenv("QRIS_IMAGE_PATH", qrisPath)

	t.Setenv("STORE_NAME", "Toko Bintang")
	t.Setenv("CATALOG_URL", "https://tokobintang.example.com")
	t.Setenv("WA_PHONE_NUMBER", "6281234567890")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected valid config to load, got %v", err)
	}
	if cfg.QRISImagePath != qrisPath || cfg.StoreName != "Toko Bintang" || cfg.CatalogURL != "https://tokobintang.example.com" {
		t.Fatalf("unexpected loaded white-label config: %+v", cfg)
	}
	if cfg.NeedsSetup() {
		t.Fatalf("expected NeedsSetup() to be false when API key and phone number are set")
	}

	t.Setenv("WA_PHONE_NUMBER", "")
	if raw := LoadRaw(); !raw.NeedsSetup() {
		t.Fatalf("expected LoadRaw().NeedsSetup() to be true when WA_PHONE_NUMBER is empty")
	}
}
