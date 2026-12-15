# WhatsApp Natural Chat Jitter & Global Pacing Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Mengganti delay mengetik statis 2 detik di `whatsapp.Client` dengan jeda baca, durasi mengetik dinamis + jitter, jeda pesan beruntun per chat, dan antrean pacing global agar perilaku bot lebih natural dan aman dari deteksi spam WhatsApp.

**Architecture:** Seluruh logika perhitungan durasi, per-chat spacing, dan global pacing dienkapsulasi ke dalam helper `sendPacer` di `internal/whatsapp/pacing.go` lalu diintegrasikan ke `SendText`, `SendImage`, dan `SendSelfText` di `internal/whatsapp/client.go`. Handler bisnis (`handler_customer.go`, `handler_supplier.go`) dan `WhatsAppSender` interface tidak diubah.

**Tech Stack:** Go (`time`, `sync`, `math/rand/v2`, `context`), `whatsmeow`, `testing`.

**Spec:** [2026-12-15-whatsapp-jitter-pacing-design.md](file:///d:/ael-project/ael-bot/docs/superpowers/specs/2026-12-15-whatsapp-jitter-pacing-design.md)

## Global Constraints
- Jeda baca (pre-typing pause): `1.0s–2.5s`, menghormati `ctx.Done()`.
- Typing dinamis: kecepatan ~14–18 karakter/detik, clamp `2.5s–9.0s`, diskalakan terhadap `TYPING_DELAY_SECONDS` (default `2s` = `1.0x`), ditambah jitter acak `±30%`. Media (`SendImage`) menambah `2.0s–3.5s`.
- Jeda pesan beruntun per-chat: `2.0s–4.0s` jika mengirim ke JID yang sama dalam jendela waktu berdekatan.
- Pacing global: minimal `500ms–1200ms` antar semua pengiriman keluar ke server WhatsApp.
- `TYPING_DELAY_SECONDS <= 0` menonaktifkan jeda baca, typing, dan jeda per-chat.
- `SendSelfText` melewati jeda baca, jeda per-chat, dan typing, namun tetap melewati pacing global.
- Sesuai `AGENTS.md`: perbarui `README.md`, pastikan `tests/smoke_test.go` tetap terisolasi dan lulus, lalu jalankan `go test -v ./tests/...` dan `go build -o bot.exe ./cmd/bot`.

## Review Focus
- `TYPING_DELAY_SECONDS <= 0` harus mengembalikan durasi `0` untuk jeda baca, typing, dan per-chat gap agar test/mode cepat tidak terhambat.
- Pembatalan `context.Context` saat menunggu global pacing, per-chat gap, atau simulasi typing harus langsung berhenti dan mengembalikan `ctx.Err()`.
- Goroutine paralel yang memanggil `WaitGlobalSlot` bersamaan harus terserialisasi dengan jarak minimal `500ms–1200ms` tanpa data race (`go test -race`).
- Input teks kosong/sangat pendek (`""`, `"ok"`) harus ter-clamp ke batas bawah (`2.5s * scale * jitter`) dan teks sangat panjang (`5000` karakter) ter-clamp ke batas atas (`9.0s * scale * jitter`).
- `SendSelfText` tidak boleh tertahan simulasi typing/jeda baca, tetapi tetap menghormati pacing global.

---

### Task 1: Implementasi `sendPacer` & Kalkulasi Durasi Dinamis (TDD)

**Files:**
- Create: `internal/whatsapp/pacing.go`
- Create: `internal/whatsapp/pacing_test.go`

**Interfaces:**
- Produces:
  - `type sendPacer struct` & `func newSendPacer(baseTypingDelay time.Duration) *sendPacer`
  - `func (p *sendPacer) ReadPause() time.Duration`
  - `func (p *sendPacer) TypingDuration(runeCount int, isMedia bool) time.Duration`
  - `func (p *sendPacer) WaitPerChatGap(ctx context.Context, chatKey string) error`
  - `func (p *sendPacer) WaitGlobalSlot(ctx context.Context) error`
  - `func (p *sendPacer) RecordChatSend(chatKey string)`
  - `func sleepContext(ctx context.Context, d time.Duration) error`

- [ ] **Step 1: Write the failing unit tests in `internal/whatsapp/pacing_test.go`**

Buat test untuk memverifikasi seluruh aturan durasi dan concurrency:
- `TestTypingDurationBoundsAndJitter`: `runeCount=0` atau `2` ter-clamp ke sekitar `2.5s` (`±30%`, i.e. `[1.75s, 3.25s]`); `runeCount=5000` ter-clamp ke sekitar `9.0s` (`±30%`, i.e. `[6.3s, 11.7s]`); `isMedia=true` menambah `2.0s–3.5s`; `baseTypingDelay <= 0` mengembalikan `0`.
- `TestReadPauseBounds`: `baseTypingDelay=2s` menghasilkan durasi dalam `[1.0s, 2.5s]`; `baseTypingDelay <= 0` mengembalikan `0`.
- `TestPerChatGapAndGlobalPacingConcurrency`: dua panggilan `WaitGlobalSlot` berurutan atau paralel memiliki jarak minimal `>= 500ms`; `RecordChatSend("a@s.whatsapp.net")` diikuti `WaitPerChatGap(ctx, "a@s.whatsapp.net")` menunggu minimal `>= 2.0s` (sedangkan untuk `"b@s.whatsapp.net"` tidak menunggu).
- `TestSleepContextCancellation`: `ctx` yang di-cancel lebih cepat mengembalikan `context.Canceled` tanpa menunggu durasi penuh.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test -v ./internal/whatsapp -run "TestTypingDuration|TestReadPause|TestPerChatGap|TestSleepContext"`
Expected: FAIL (undefined `newSendPacer` / `sleepContext`).

- [ ] **Step 3: Implement `internal/whatsapp/pacing.go`**

Implementasikan `sendPacer` menggunakan `math/rand/v2` dan `sync.Mutex`:
- `scale := float64(baseTypingDelay) / float64(2*time.Second)` (jika `baseTypingDelay <= 0`, nonaktifkan fitur typing/read/per-chat).
- Kecepatan acak per pesan antara `14.0` dan `18.0` karakter/detik, clamp `[2.5s, 9.0s]`, kalikan `scale`, lalu terapkan jitter `0.70 + rand*0.60` (`±30%`). Jika `isMedia`, tambahkan `2.0s + rand*1.5s` (dikalikan `scale`).
- `WaitPerChatGap`: cek `lastChatSend[chatKey]`; jika `time.Since(last) < 6*time.Second`, tunggu `2.0s + rand*2.0s` (menghormati `ctx`).
- `WaitGlobalSlot`: kunci `globalMu` (atau simpan `nextAllowedGlobal time.Time` di bawah `mu`), reservasi slot `max(now, nextAllowedGlobal)` dengan jarak `500ms + rand*700ms`, lalu tidur di luar lock menggunakan `sleepContext`.
- `sleepContext(ctx, d)`: return `nil` jika `d <= 0`; gunakan `time.NewTimer(d)` + `select` terhadap `ctx.Done()`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -v ./internal/whatsapp -run "TestTypingDuration|TestReadPause|TestPerChatGap|TestSleepContext"`
Expected: PASS

---

### Task 2: Integrasikan `sendPacer` ke `whatsapp.Client`

**Files:**
- Modify: `internal/whatsapp/client.go:25-62` (struct `Client` & `NewClient`)
- Modify: `internal/whatsapp/client.go:145-248` (`simulateTyping`, `SendText`, `SendImage`, `SendSelfText`)

**Interfaces:**
- Consumes: `sendPacer`, `newSendPacer`, `sleepContext` dari `internal/whatsapp/pacing.go`
- Produces: `Client.SendText`, `Client.SendImage`, `Client.SendSelfText` (signature tetap sama, perilaku kini memiliki jeda baca, typing dinamis, per-chat spacing, dan global pacing).

- [ ] **Step 1: Tambahkan field `pacer *sendPacer` pada `Client` dan inisialisasi di `NewClient`**

Di `NewClient`, inisialisasi `pacer: newSendPacer(cfg.TypingDelay)`.

- [ ] **Step 2: Perbarui `simulateTyping`, `SendText`, `SendImage`, dan `SendSelfText`**

- Ubah `simulateTyping(ctx context.Context, to types.JID, text string, isMedia bool)`:
  1. Jika `c.cfg.TypingDelay <= 0`, langsung return.
  2. Tunggu `c.pacer.ReadPause()` via `sleepContext(ctx, ...)`. Jika `ctx.Err() != nil`, return.
  3. Kirim `ChatPresenceComposing`, tunggu `c.pacer.TypingDuration(utf8.RuneCountInString(text), isMedia)` via `sleepContext`, lalu kirim `ChatPresencePaused`.
- Di `SendText`:
  1. `if err := c.pacer.WaitPerChatGap(ctx, to.ToNonAD().String()); err != nil { return "", err }`
  2. `c.simulateTyping(ctx, to, text, false)`
  3. `if err := c.pacer.WaitGlobalSlot(ctx); err != nil { return "", err }`
  4. `sendMessageWithPreRegister(...)` -> jika sukses, `c.pacer.RecordChatSend(to.ToNonAD().String())`.
- Di `SendImage`:
  1. Baca file & deteksi mimeType seperti sekarang.
  2. `if err := c.pacer.WaitPerChatGap(ctx, to.ToNonAD().String()); err != nil { return "", err }`
  3. `c.simulateTyping(ctx, to, caption, true)`
  4. Upload media, lalu `if err := c.pacer.WaitGlobalSlot(ctx); err != nil { return "", err }`
  5. `sendMessageWithPreRegister(...)` -> jika sukses, `c.pacer.RecordChatSend(to.ToNonAD().String())`.
- Di `SendSelfText`:
  1. Ambil `ownJID`.
  2. `if err := c.pacer.WaitGlobalSlot(ctx); err != nil { return err }`
  3. Panggil `c.sendMessageWithPreRegister(ctx, ownJID, &waE2E.Message{Conversation: proto.String(text)})` langsung (melewati jeda baca, per-chat gap, dan `simulateTyping`).

- [ ] **Step 3: Run package tests**

Run: `go test -v ./internal/whatsapp/...`
Expected: PASS

---

### Task 3: Sinkronisasi Dokumentasi & Verifikasi Penuh (`AGENTS.md`)

**Files:**
- Modify: `README.md:61`
- Verify: `tests/smoke_test.go`

- [ ] **Step 1: Perbarui `README.md`**

Perbarui baris 61 pada `README.md` dari deskripsi statis 2 detik menjadi penjelasan **Simulasi Mengetik Dinamis, Jitter & Global Pacing** (jeda baca `1.0s–2.5s`, durasi mengetik proporsional panjang teks `2.5s–9.0s` dengan jitter `±30%`, jeda pesan beruntun per chat `2.0s–4.0s`, serta pacing global `500ms–1200ms`, dengan `SendSelfText` tetap cepat).

- [ ] **Step 2: Jalankan seluruh pengujian & kompilasi sesuai `AGENTS.md`**

Run:
1. `go test -v ./...`
2. `go test -v ./tests/...`
3. `go build -o bot.exe ./cmd/bot`

Expected: Semua unit test dan smoke test PASS, serta `bot.exe` terkompilasi tanpa error.
