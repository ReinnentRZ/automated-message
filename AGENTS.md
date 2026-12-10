# Aeris Store WhatsApp Bot (`aeris-bot`) — Engineering Rules

## Aturan Sinkronisasi Fitur, Dokumentasi, dan Pengujian
Setiap kali ada penambahan, perubahan, atau penghapusan fitur, perintah admin, atau struktur konfigurasi pada `aeris-bot`, agen WAJIB melakukan tiga hal sebelum menyelesaikan tugas:
1. Memperbarui `README.md` pada bagian fitur, konfigurasi, atau daftar perintah admin yang relevan agar dokumentasi selalu sinkron dengan kode terbaru.
2. Menambahkan atau memperbarui skenario pengujian di `tests/smoke_test.go`.
3. Menjalankan `go test -v ./tests/...` dan `go build -o bot.exe ./cmd/bot` untuk memastikan seluruh pengujian dan kompilasi lulus tanpa error.

## Architecture Guardrails
- Keep `Gemini` strictly as a structured JSON parser / multimodal vision auditor (`google.golang.org/genai`); store templates (`FormPembelianTemplate`, `BuildNotaTagihan`, `TemplatePaymentSuccess`) must remain deterministic Go constants/helpers.
- Preserve **Stealth Reseller** isolation: never leak customer phone numbers, sell prices, or payment receipts to supplier groups or supplier admin DMs.
- Keep `tests/smoke_test.go` isolated from production runtime databases by using in-memory SQLite (`database.Open(":memory:")`) and mocked `whatsapp.WhatsAppSender` / `whatsapp.GeminiClient` interfaces.
