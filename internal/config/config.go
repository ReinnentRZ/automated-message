package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config holds all runtime configuration for the WhatsApp Reseller Bot.
type Config struct {
	StoreName            string
	CatalogURL           string
	GeminiAPIKey         string
	GeminiModel          string
	DBPath               string
	WASessionDBPath      string
	WAPhoneNumber        string
	QRISImagePath        string
	SetupPort            string
	StockCheckTimeout    time.Duration
	FailoverPollInterval time.Duration
	AutoPauseDuration    time.Duration
	DMDebounceDuration   time.Duration
	TypingDelay          time.Duration
	LogLevel             string
}

// LoadRaw reads environment variables (loading .env if present) and applies safe defaults
// without failing on missing required fields (used to detect first-run setup mode).
func LoadRaw() *Config {
	// Ignore missing .env file so container/host env vars or Web Setup Wizard work cleanly.
	_ = godotenv.Overload()

	return &Config{
		StoreName:            getEnvString("STORE_NAME", "Toko Digital"),
		CatalogURL:           strings.TrimSpace(os.Getenv("CATALOG_URL")),
		GeminiAPIKey:         strings.TrimSpace(os.Getenv("GEMINI_API_KEY")),
		GeminiModel:          getEnvString("GEMINI_MODEL", "gemini-3.5-flash-lite"),
		DBPath:               getEnvString("DB_PATH", "data/store.db"),
		WASessionDBPath:      getEnvString("WA_SESSION_DB_PATH", "data/session.db"),
		WAPhoneNumber:        SanitizePhoneNumber(os.Getenv("WA_PHONE_NUMBER")),
		QRISImagePath:        getEnvString("QRIS_IMAGE_PATH", "assets/qris.jpg"),
		SetupPort:            getEnvString("SETUP_PORT", "8080"),
		StockCheckTimeout:    time.Duration(getEnvInt("STOCK_CHECK_TIMEOUT_SECONDS", 300)) * time.Second,
		FailoverPollInterval: time.Duration(getEnvInt("FAILOVER_POLL_INTERVAL_SECONDS", 30)) * time.Second,
		AutoPauseDuration:    time.Duration(getEnvInt("AUTO_PAUSE_MINUTES", 60)) * time.Minute,
		DMDebounceDuration:   time.Duration(getEnvInt("DM_DEBOUNCE_SECONDS", 4)) * time.Second,
		TypingDelay:          time.Duration(getEnvInt("TYPING_DELAY_SECONDS", 2)) * time.Second,
		LogLevel:             strings.ToUpper(getEnvString("LOG_LEVEL", "INFO")),
	}
}

// NeedsSetup returns true when essential first-run configuration (GEMINI_API_KEY or WA_PHONE_NUMBER)
// has not been provided yet.
func (c *Config) NeedsSetup() bool {
	return strings.TrimSpace(c.GeminiAPIKey) == "" || strings.TrimSpace(c.WAPhoneNumber) == ""
}

// Validate performs fail-fast checks on required runtime configuration and assets.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.GeminiAPIKey) == "" {
		return fmt.Errorf("GEMINI_API_KEY is required (set it in .env or environment)")
	}

	qrisInfo, err := os.Stat(c.QRISImagePath)
	if err != nil {
		return fmt.Errorf("QRIS image %q is required and must exist before startup: %w", c.QRISImagePath, err)
	}
	if qrisInfo.IsDir() {
		return fmt.Errorf("QRIS_IMAGE_PATH %q must be a file, not a directory", c.QRISImagePath)
	}
	return nil
}

// Load reads environment variables and validates all required configuration fail-fast.
func Load() (*Config, error) {
	cfg := LoadRaw()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func getEnvString(key, fallback string) string {
	if val := strings.TrimSpace(os.Getenv(key)); val != "" {
		return val
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	val := strings.TrimSpace(os.Getenv(key))
	if val == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(val)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

// SanitizePhoneNumber strips non-digit characters from a phone number string.
func SanitizePhoneNumber(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
