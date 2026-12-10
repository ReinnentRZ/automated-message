package setup

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"aeris-bot/internal/config"
	"aeris-bot/internal/database"
	"aeris-bot/internal/whatsapp"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"
)

// WizardResult holds the initialized runtime resources produced when first-run setup completes.
type WizardResult struct {
	Config   *config.Config
	DB       *sql.DB
	Repo     *database.Repository
	WAClient *whatsapp.Client
}

type wizardState struct {
	mu       sync.Mutex
	pairCode string
	paired   bool
	errMsg   string
	db       *sql.DB
	repo     *database.Repository
	wa       *whatsapp.Client
	cfg      *config.Config
}

// RunWizard starts a temporary HTTP setup server (default :8080) allowing new users to
// configure store branding, Gemini API key, WhatsApp number, and QRIS image in a browser,
// displays the 8-digit Pair Code on the page, and shuts down automatically once paired.
func RunWizard(ctx context.Context, cfg *config.Config) (*WizardResult, error) {
	st := &wizardState{cfg: cfg}
	pairedCh := make(chan struct{})
	var closeOnce sync.Once
	signalPaired := func() {
		closeOnce.Do(func() { close(pairedCh) })
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, qrisErr := os.Stat(cfg.QRISImagePath)
		data := map[string]any{
			"StoreName":  cfg.StoreName,
			"CatalogURL": cfg.CatalogURL,
			"Phone":      cfg.WAPhoneNumber,
			"HasQRIS":    qrisErr == nil,
		}
		if err := wizardHTMLTemplate.Execute(w, data); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		resp := map[string]any{
			"pair_code": st.pairCode,
			"paired":    st.paired,
			"error":     st.errMsg,
		}
		st.mu.Unlock()
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("/api/setup", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "gagal membaca form: " + err.Error()})
			return
		}

		storeName := strings.TrimSpace(r.FormValue("store_name"))
		if storeName == "" {
			storeName = "Toko Digital"
		}
		catalogURL := strings.TrimSpace(r.FormValue("catalog_url"))
		apiKey := strings.TrimSpace(r.FormValue("gemini_api_key"))
		phone := config.SanitizePhoneNumber(r.FormValue("wa_phone_number"))

		if apiKey == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Gemini API Key wajib diisi."})
			return
		}
		if len(phone) < 8 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Nomor WhatsApp bot wajib diisi dengan kode negara (contoh: 6281234567890)."})
			return
		}

		// Handle QRIS image upload if provided, otherwise verify an existing file exists.
		file, _, fileErr := r.FormFile("qris_image")
		if fileErr == nil {
			defer file.Close()
			imgBytes, readErr := io.ReadAll(io.LimitReader(file, 10<<20))
			if readErr != nil || len(imgBytes) == 0 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Gagal membaca file gambar QRIS."})
				return
			}
			if dir := filepath.Dir(cfg.QRISImagePath); dir != "" && dir != "." {
				if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Gagal membuat direktori assets: " + mkErr.Error()})
					return
				}
			}
			if wrErr := os.WriteFile(cfg.QRISImagePath, imgBytes, 0o644); wrErr != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Gagal menyimpan QRIS: " + wrErr.Error()})
				return
			}
		} else if _, statErr := os.Stat(cfg.QRISImagePath); statErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Silakan upload gambar QRIS toko Anda (JPG/PNG)."})
			return
		}

		cfg.StoreName = storeName
		cfg.CatalogURL = catalogURL
		cfg.GeminiAPIKey = apiKey
		cfg.WAPhoneNumber = phone

		if err := WriteEnvFile(".env", cfg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Gagal menyimpan file .env: " + err.Error()})
			return
		}
		applyEnvVars(cfg)

		st.mu.Lock()
		if st.wa != nil {
			st.wa.Disconnect()
			st.wa = nil
		}
		if st.db != nil {
			_ = st.db.Close()
			st.db = nil
		}
		st.errMsg = ""
		st.pairCode = ""
		st.mu.Unlock()

		db, err := database.Open(cfg.DBPath)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Gagal inisialisasi database: " + err.Error()})
			return
		}
		repo := database.NewRepository(db)

		waClient, err := whatsapp.NewClient(ctx, cfg, repo)
		if err != nil {
			_ = db.Close()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Gagal inisialisasi WhatsApp client: " + err.Error()})
			return
		}

		waClient.AddEventHandler(func(evt any) {
			switch evt.(type) {
			case *events.PairSuccess, *events.Connected:
				if waClient.Raw().Store != nil && waClient.Raw().Store.ID != nil {
					st.mu.Lock()
					st.paired = true
					st.mu.Unlock()
					signalPaired()
				}
			}
		})

		st.mu.Lock()
		st.db = db
		st.repo = repo
		st.wa = waClient
		st.mu.Unlock()

		if waClient.Raw().Store.ID != nil {
			if err := waClient.Raw().Connect(); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Gagal connect WhatsApp: " + err.Error()})
				return
			}
			st.mu.Lock()
			st.paired = true
			st.mu.Unlock()
			signalPaired()
			writeJSON(w, http.StatusOK, map[string]any{"status": "paired", "pair_code": ""})
			return
		}

		if err := waClient.Raw().Connect(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Gagal connect WhatsApp untuk pairing: " + err.Error()})
			return
		}

		// Brief pause for WebSocket connection readiness before requesting PairPhone.
		select {
		case <-ctx.Done():
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "Setup dibatalkan."})
			return
		case <-time.After(2 * time.Second):
		}

		code, err := waClient.Raw().PairPhone(ctx, cfg.WAPhoneNumber, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
		if err != nil {
			waClient.Disconnect()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Gagal meminta Pair Code WhatsApp: " + err.Error()})
			return
		}

		st.mu.Lock()
		st.pairCode = code
		st.mu.Unlock()

		log.Printf("[SetupWizard] Pair Code untuk %s: %s", cfg.WAPhoneNumber, code)
		writeJSON(w, http.StatusOK, map[string]any{"status": "pairing", "pair_code": code})
	})

	addr := ":" + cfg.SetupPort
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("[SetupWizard] Konfigurasi awal belum lengkap. Buka http://localhost:%s di browser untuk Setup Wizard.", cfg.SetupPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		st.mu.Lock()
		if st.wa != nil {
			st.wa.Disconnect()
		}
		if st.db != nil {
			_ = st.db.Close()
		}
		st.mu.Unlock()
		return nil, ctx.Err()

	case err := <-errCh:
		return nil, fmt.Errorf("setup wizard server error on %s: %w", addr, err)

	case <-pairedCh:
		// Give browser polling 1.5s to receive {"paired": true} before closing the HTTP server.
		time.Sleep(1500 * time.Millisecond)
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)

		st.mu.Lock()
		res := &WizardResult{
			Config:   st.cfg,
			DB:       st.db,
			Repo:     st.repo,
			WAClient: st.wa,
		}
		st.mu.Unlock()
		log.Println("[SetupWizard] Pairing berhasil! Server setup ditutup dan bot mulai beroperasi.")
		return res, nil
	}
}

// WriteEnvFile persists white-label and runtime configuration cleanly to a .env file.
func WriteEnvFile(path string, cfg *config.Config) error {
	content := fmt.Sprintf(`# Generated by Web Setup Wizard
STORE_NAME=%s
CATALOG_URL=%s
GEMINI_API_KEY=%s
GEMINI_MODEL=%s
WA_PHONE_NUMBER=%s
DB_PATH=%s
WA_SESSION_DB_PATH=%s
QRIS_IMAGE_PATH=%s
SETUP_PORT=%s
STOCK_CHECK_TIMEOUT_SECONDS=%d
FAILOVER_POLL_INTERVAL_SECONDS=%d
AUTO_PAUSE_MINUTES=%d
DM_DEBOUNCE_SECONDS=%d
TYPING_DELAY_SECONDS=%d
LOG_LEVEL=%s
`,
		strconv.Quote(cfg.StoreName),
		strconv.Quote(cfg.CatalogURL),
		strconv.Quote(cfg.GeminiAPIKey),
		strconv.Quote(cfg.GeminiModel),
		strconv.Quote(cfg.WAPhoneNumber),
		strconv.Quote(cfg.DBPath),
		strconv.Quote(cfg.WASessionDBPath),
		strconv.Quote(cfg.QRISImagePath),
		strconv.Quote(cfg.SetupPort),
		int(cfg.StockCheckTimeout.Seconds()),
		int(cfg.FailoverPollInterval.Seconds()),
		int(cfg.AutoPauseDuration.Minutes()),
		int(cfg.DMDebounceDuration.Seconds()),
		int(cfg.TypingDelay.Seconds()),
		strconv.Quote(cfg.LogLevel),
	)
	return os.WriteFile(path, []byte(content), 0o600)
}

func applyEnvVars(cfg *config.Config) {
	_ = os.Setenv("STORE_NAME", cfg.StoreName)
	_ = os.Setenv("CATALOG_URL", cfg.CatalogURL)
	_ = os.Setenv("GEMINI_API_KEY", cfg.GeminiAPIKey)
	_ = os.Setenv("GEMINI_MODEL", cfg.GeminiModel)
	_ = os.Setenv("WA_PHONE_NUMBER", cfg.WAPhoneNumber)
	_ = os.Setenv("DB_PATH", cfg.DBPath)
	_ = os.Setenv("WA_SESSION_DB_PATH", cfg.WASessionDBPath)
	_ = os.Setenv("QRIS_IMAGE_PATH", cfg.QRISImagePath)
	_ = os.Setenv("SETUP_PORT", cfg.SetupPort)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

var wizardHTMLTemplate = template.Must(template.New("wizard").Parse(`<!DOCTYPE html>
<html lang="id">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>Setup Wizard - WhatsApp Reseller Bot</title>
  <style>
    :root { font-family: system-ui, -apple-system, sans-serif; background: #0f172a; color: #e2e8f0; }
    body { margin: 0; padding: 24px; display: flex; justify-content: center; }
    .card { width: 100%; max-width: 520px; background: #1e293b; border: 1px solid #334155; border-radius: 16px; padding: 28px; box-shadow: 0 20px 40px rgba(0,0,0,0.4); }
    h1 { margin: 0 0 6px; font-size: 22px; color: #f8fafc; }
    p.sub { margin: 0 0 20px; font-size: 14px; color: #94a3b8; }
    label { display: block; font-size: 13px; font-weight: 600; margin: 14px 0 6px; color: #cbd5e1; }
    input[type="text"], input[type="url"], input[type="password"], input[type="file"] {
      width: 100%; box-sizing: border-box; padding: 10px 12px; border-radius: 8px;
      border: 1px solid #475569; background: #0f172a; color: #f8fafc; font-size: 14px;
    }
    button {
      margin-top: 20px; width: 100%; padding: 12px; border: 0; border-radius: 10px;
      background: #10b981; color: #06281e; font-weight: 700; font-size: 15px; cursor: pointer;
    }
    button:disabled { opacity: 0.6; cursor: not-allowed; }
    .box { margin-top: 18px; padding: 16px; border-radius: 10px; display: none; }
    .box.err { background: #450a0a; border: 1px solid #dc2626; color: #fecaca; }
    .box.pair { background: #064e3b; border: 1px solid #10b981; color: #d1fae5; text-align: center; }
    .code { font-size: 32px; font-weight: 800; letter-spacing: 4px; margin: 10px 0; color: #ffffff; }
    small { color: #94a3b8; font-size: 12px; }
  </style>
</head>
<body>
  <div class="card">
    <h1>Setup Wizard Bot Toko Digital</h1>
    <p class="sub">Lengkapi konfigurasi toko Anda untuk membuat <code>.env</code> dan menautkan WhatsApp.</p>
    <form id="setupForm">
      <label for="store_name">Nama Toko (STORE_NAME)</label>
      <input id="store_name" name="store_name" type="text" value="{{.StoreName}}" placeholder="Contoh: Aeris Store" required />

      <label for="catalog_url">Link Katalog Website (CATALOG_URL)</label>
      <input id="catalog_url" name="catalog_url" type="url" value="{{.CatalogURL}}" placeholder="https://link-katalog-anda.com" />

      <label for="gemini_api_key">Google Gemini API Key (GEMINI_API_KEY)</label>
      <input id="gemini_api_key" name="gemini_api_key" type="password" placeholder="Tempel API Key dari Google AI Studio" required />

      <label for="wa_phone_number">Nomor WhatsApp Bot (628xxx)</label>
      <input id="wa_phone_number" name="wa_phone_number" type="text" value="{{.Phone}}" placeholder="6281234567890" required />

      <label for="qris_image">Gambar QRIS Toko (JPG/PNG){{if .HasQRIS}} — <small>QRIS sudah ada, upload jika ingin ganti</small>{{end}}</label>
      <input id="qris_image" name="qris_image" type="file" accept="image/jpeg,image/png" {{if not .HasQRIS}}required{{end}} />

      <button type="submit" id="submitBtn">Simpan Konfigurasi &amp; Minta Pair Code</button>
    </form>

    <div id="errBox" class="box err"></div>
    <div id="pairBox" class="box pair">
      <div>Masukkan <strong>Pair Code 8 Digit</strong> ini di WhatsApp HP Anda:</div>
      <div class="code" id="pairCode">--------</div>
      <div><small>WhatsApp &rarr; Perangkat Tertaut &rarr; Tautkan Perangkat &rarr; Tautkan dengan nomor telepon saja</small></div>
      <div id="pairStatus" style="margin-top:10px;font-weight:600;">Menunggu penautan perangkat...</div>
    </div>
  </div>

  <script>
    const form = document.getElementById('setupForm');
    const btn = document.getElementById('submitBtn');
    const errBox = document.getElementById('errBox');
    const pairBox = document.getElementById('pairBox');
    const pairCode = document.getElementById('pairCode');
    const pairStatus = document.getElementById('pairStatus');
    let pollTimer = null;

    function showError(msg) {
      errBox.textContent = msg;
      errBox.style.display = 'block';
    }

    function startPolling() {
      if (pollTimer) clearInterval(pollTimer);
      pollTimer = setInterval(async () => {
        try {
          const res = await fetch('/api/status');
          const data = await res.json();
          if (data.paired) {
            clearInterval(pollTimer);
            pairStatus.textContent = '✅ WhatsApp berhasil terhubung! Setup Wizard selesai, bot sedang berjalan...';
          }
        } catch (_) {}
      }, 1500);
    }

    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      errBox.style.display = 'none';
      btn.disabled = true;
      btn.textContent = 'Menghubungkan ke WhatsApp...';

      try {
        const res = await fetch('/api/setup', { method: 'POST', body: new FormData(form) });
        const data = await res.json();
        if (!res.ok) {
          showError(data.error || 'Terjadi kesalahan.');
          btn.disabled = false;
          btn.textContent = 'Simpan Konfigurasi & Minta Pair Code';
          return;
        }
        pairBox.style.display = 'block';
        if (data.status === 'paired') {
          pairCode.textContent = 'TERTAUT';
          pairStatus.textContent = '✅ WhatsApp sudah tertaut! Memulai bot...';
        } else {
          pairCode.textContent = data.pair_code;
          startPolling();
        }
      } catch (err) {
        showError('Gagal menghubungi server setup: ' + err.message);
        btn.disabled = false;
        btn.textContent = 'Simpan Konfigurasi & Minta Pair Code';
      }
    });
  </script>
</body>
</html>`))
