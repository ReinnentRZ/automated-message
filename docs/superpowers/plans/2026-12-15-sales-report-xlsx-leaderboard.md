# Sales Report (.xlsx), Multi-Period `/rekap`, & Customer Leaderboard Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Menambahkan laporan penjualan harian, mingguan, dan bulanan dalam bentuk file `.xlsx` 3-tab (`Ringkasan`, `Detail Transaksi`, `Leaderboard` ganda) yang dikirim otomatis pada pukul `00:00` (dengan catch-up jika bot sempat mati, dan diam jika 0 transaksi) serta dapat dipanggil manual lewat `/rekap [harian|mingguan|bulanan]` di Self-Chat.

**Architecture:** Query rentang tanggal, leaderboard, dan state dedup (`bot_settings`) ditambahkan di `internal/database`. Package baru `internal/report` menggunakan `github.com/xuri/excelize/v2` untuk menghasilkan workbook `.xlsx` dan teks ringkasan. `whatsapp.Client` mendapat `SendDocument`/`SendSelfDocument`, `router.go` memperluas `/rekap`, dan `internal/worker/recap.go` menjalankan penjadwalan `00:00` di dalam `cmd/bot/main.go`.

**Tech Stack:** Go, SQLite (`mattn/go-sqlite3`), `github.com/xuri/excelize/v2`, `whatsmeow`, `testing`.

**Spec:** [2026-12-15-sales-report-xlsx-leaderboard-design.md](file:///d:/ael-project/ael-bot/docs/superpowers/specs/2026-12-15-sales-report-xlsx-leaderboard-design.md)

## Global Constraints
- White-label: semua judul laporan & nama file menggunakan `STORE_NAME` secara dinamis.
- Omzet, modal, profit, dan peringkat leaderboard hanya menghitung order berstatus `COMPLETED`.
- Di tab `Detail Transaksi`, order non-`COMPLETED` (`PENDING`, `OUT_OF_STOCK`, `CANCELLED`) tetap dicatat sebagai baris transaksi, tetapi kolom `Harga Jual`, `Modal`, dan `Profit` diisi `0` agar penjumlahan kolom Excel cocok persis dengan tab `Ringkasan`.
- Nomor HP / JID disimpan sebagai string di Excel agar tidak berubah menjadi notasi ilmiah.
- Tab `Leaderboard` mengikuti periode laporan dan memuat 2 tabel Top 10: (1) Paling Sering Order (`order_count DESC, total_spend DESC`), (2) Nominal Belanja Tertinggi (`total_spend DESC, order_count DESC`).
- Jadwal otomatis `00:00` lokal: harian (kemarin), mingguan (Senin–Minggu lalu pada Senin `00:00`), bulanan (bulan lalu pada tanggal 1 `00:00`), dengan **catch-up saat bot menyala kembali**, **first-run seed** agar tidak mengirim laporan historis lama, dan **tidak mengirim apa pun jika `TotalOrdersCount == 0`**.
- Sesuai `AGENTS.md`: perbarui `README.md`, perbarui `tests/smoke_test.go`, lalu verifikasi dengan `go test -v ./tests/...`, `go test -v ./...`, dan `go build -o bot.exe ./cmd/bot`.

## Review Focus
- SQLite menyimpan `created_at` sebagai UTC (`CURRENT_TIMESTAMP`); query rentang `[start, end)` wajib membandingkan timestamp UTC (`start.UTC()` s/d `end.UTC()`) agar batas pukul `00:00` WIB/lokal tidak bergeser 7 jam.
- Jika `SendSelfDocument` gagal saat jadwal `00:00` (mis. koneksi WA terputus sementara), `last_*_recap` di `bot_settings` TIDAK boleh ditandai terkirim agar percobaan berikutnya tetap melakukan catch-up.
- Pada first-run dengan database lama yang sudah memiliki transaksi historis, `RecapWorker` harus melakukan seed penanda periode sebelumnya sekali saja agar tidak langsung membanjiri Self-Chat saat startup.
- Periode dengan `0` transaksi pada jadwal otomatis tidak mengirim pesan/file apapun, tetapi tetap menandai `last_*_recap` selesai; sedangkan `/rekap` manual tetap membalas dengan ringkasan `0` order.
- Pelanggan tanpa `customer_phone` (kosong di form) tetap muncul rapi di leaderboard menggunakan `customer_jid` tanpa error/blank baris.

---

### Task 1: Database `bot_settings`, Range Recap, Order Listing, & Dual Leaderboard (TDD)

**Files:**
- Modify: `internal/database/sqlite.go` (tambah tabel `bot_settings` di `migrate`)
- Modify: `internal/database/repository.go` (tambah struct & query)
- Modify: `internal/database/repository_test.go` (tambah unit test)

**Interfaces:**
- Produces:
  - `type CustomerRankEntry struct { CustomerJID, CustomerPhone string; OrderCount int; TotalSpend int64; LastOrderAt time.Time }`
  - `type CustomerLeaderboards struct { ByFrequency []CustomerRankEntry; BySpend []CustomerRankEntry }`
  - `func (r *Repository) GetRecapByRange(ctx context.Context, start, end time.Time) (*DailyRecap, error)`
  - `func (r *Repository) ListOrdersByRange(ctx context.Context, start, end time.Time) ([]Order, error)`
  - `func (r *Repository) GetCustomerLeaderboards(ctx context.Context, start, end time.Time, limit int) (*CustomerLeaderboards, error)`
  - `func (r *Repository) GetBotSetting(ctx context.Context, key string) (string, bool, error)`
  - `func (r *Repository) SetBotSetting(ctx context.Context, key, value string) error`

- [ ] **Step 1: Write failing tests in `internal/database/repository_test.go`**

Tambahkan `TestRangeRecapOrdersLeaderboardAndSettings`:
- Seed beberapa order pada rentang tanggal yang berbeda (sebagian `COMPLETED`, sebagian `CANCELLED`/`CHECKING_STOCK`, sebagian di luar rentang).
- Pastikan `GetRecapByRange` hanya menjumlahkan `COMPLETED` untuk revenue/cost/profit dan memisahkan batas `[start, end)` dengan tepat (termasuk konversi UTC).
- Pastikan `ListOrdersByRange` mengembalikan semua order di rentang secara kronologis.
- Pastikan `GetCustomerLeaderboards` menghasilkan 2 urutan berbeda: Customer A (3 order @ Rp 10.000 = Rp 30.000) #1 di `ByFrequency`, sedangkan Customer B (1 order @ Rp 100.000) #1 di `BySpend`.
- Pastikan `GetBotSetting` / `SetBotSetting` mendukung miss (`ok == false`), insert, dan upsert.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test -v ./internal/database -run TestRangeRecapOrdersLeaderboardAndSettings`
Expected: FAIL (undefined methods).

- [ ] **Step 3: Implement schema & repository methods**

- Tambah `CREATE TABLE IF NOT EXISTS bot_settings (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP);` di `sqlite.go`.
- Implementasikan `GetRecapByRange`, `ListOrdersByRange`, `GetCustomerLeaderboards` (bandingkan `created_at >= ? AND created_at < ?` dengan format UTC `"2006-01-02 15:04:05"`), `GetBotSetting`, dan `SetBotSetting` di `repository.go`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -v ./internal/database/...`
Expected: PASS

---

### Task 2: Generator `.xlsx` 3-Tab & Formatter Ringkasan (`internal/report`) (TDD)

**Files:**
- Modify: `go.mod`, `go.sum` (`go get github.com/xuri/excelize/v2`)
- Create: `internal/report/xlsx.go`
- Create: `internal/report/xlsx_test.go`

**Interfaces:**
- Consumes: `database.DailyRecap`, `database.Order`, `database.CustomerLeaderboards`
- Produces:
  - `type PeriodKind string` (`PeriodDaily`, `PeriodWeekly`, `PeriodMonthly`)
  - `type PeriodWindow struct { Kind PeriodKind; Key string; Label string; Start time.Time; End time.Time; FileName string }`
  - `type SalesReportInput struct { StoreName string; Period PeriodWindow; Recap *database.DailyRecap; Orders []database.Order; Leaderboards *database.CustomerLeaderboards }`
  - `func BuildSalesWorkbook(in SalesReportInput) ([]byte, error)`
  - `func FormatRecapCaption(in SalesReportInput) string`
  - `func WindowForCurrent(kind PeriodKind, now time.Time) PeriodWindow`
  - `func WindowForPrevious(kind PeriodKind, now time.Time) PeriodWindow`

- [ ] **Step 1: Add `excelize/v2` dependency**

Run: `go get github.com/xuri/excelize/v2`
Expected: Exit code 0.

- [ ] **Step 2: Write failing tests in `internal/report/xlsx_test.go`**

- `TestBuildSalesWorkbookSheetsAndValues`: bangun `.xlsx` berisi 1 order `COMPLETED` (sell 50000, cost 20000) dan 1 order `CANCELLED` (sell 35000, cost 15000) + leaderboard ganda. Buka ulang byte hasilnya dengan `excelize.OpenReader`:
  - Pastikan ada 3 sheet: `Ringkasan`, `Detail Transaksi`, `Leaderboard`.
  - Pastikan di `Detail Transaksi`, baris `CANCELLED` memiliki `Harga Jual = 0`, `Modal = 0`, `Profit = 0`, dan nomor HP tersimpan sebagai string utuh.
  - Pastikan di `Leaderboard`, terdapat 2 bagian ranking (*Top Pelanggan Paling Sering Order* dan *Top Pelanggan Nominal Belanja Tertinggi*).
- `TestPeriodWindows`: verifikasi batas `WindowForPrevious` dan `WindowForCurrent` untuk harian, mingguan (Senin–Minggu), dan bulanan (tanggal 1–akhir bulan).

- [ ] **Step 3: Run test to verify it fails**

Run: `go test -v ./internal/report/...`
Expected: FAIL.

- [ ] **Step 4: Implement `internal/report/xlsx.go`**

Implementasikan `WindowForCurrent`, `WindowForPrevious`, `BuildSalesWorkbook`, dan `FormatRecapCaption` (termasuk Top 3 kedua leaderboard dalam teks caption).

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test -v ./internal/report/...`
Expected: PASS

---

### Task 3: `SendDocument` / `SendSelfDocument` & Perluasan `/rekap` di WhatsApp

**Files:**
- Modify: `internal/whatsapp/router.go` (`WhatsAppSender` interface, `/menu`, `/rekap [harian|mingguan|bulanan]`)
- Modify: `internal/whatsapp/client.go` (`SendDocument`, `SendSelfDocument`)

**Interfaces:**
- Consumes: `internal/report` (`SalesReportInput`, `BuildSalesWorkbook`, `FormatRecapCaption`, `WindowForCurrent`)
- Produces:
  - `WhatsAppSender.SendDocument(ctx context.Context, to types.JID, fileName string, data []byte, mimeType, caption string) (types.MessageID, error)`
  - `WhatsAppSender.SendSelfDocument(ctx context.Context, fileName string, data []byte, mimeType, caption string) error`

- [ ] **Step 1: Implement `SendDocument` dan `SendSelfDocument` di `internal/whatsapp/client.go`**

Upload via `c.raw.Upload(ctx, data, whatsmeow.MediaDocument)`, susun `&waE2E.DocumentMessage{Caption, Mimetype, FileName, Title, URL, DirectPath, MediaKey, FileEncSHA256, FileSHA256, FileLength}`, hormati `c.pacer.WaitGlobalSlot(ctx)` dan `sendMessageWithPreRegister`.

- [ ] **Step 2: Perbarui `WhatsAppSender`, `/menu`, dan `/rekap` di `internal/whatsapp/router.go`**

- Parse argumen `/rekap`: kosong atau `harian` → `PeriodDaily`, `mingguan` → `PeriodWeekly`, `bulanan` → `PeriodMonthly` (selain itu balas petunjuk format).
- Ambil `GetRecapByRange`, `ListOrdersByRange`, `GetCustomerLeaderboards(limit=10)` untuk `WindowForCurrent(kind, time.Now())`.
- Bangun caption & workbook `.xlsx`, kirim lewat `r.wa.SendSelfDocument(...)` (MIME `application/vnd.openxmlformats-officedocument.spreadsheetml.sheet`); jika gagal kirim dokumen, fallback ke `reply(caption)`.
- Perbarui mock di `internal/whatsapp/router_test.go` jika mengimplementasikan `WhatsAppSender`.

- [ ] **Step 3: Run package tests**

Run: `go test -v ./internal/whatsapp/...`
Expected: PASS

---

### Task 4: Scheduled `00:00` `RecapWorker` (Catch-Up, First-Run Seed, Zero-Order Skip) & Wiring `main.go` (TDD)

**Files:**
- Create: `internal/worker/recap.go`
- Create: `internal/worker/recap_test.go`
- Modify: `cmd/bot/main.go` (start & shutdown `RecapWorker`)

**Interfaces:**
- Consumes: `database.Repository`, `internal/report`, dan interface `RecapSender` (`SendSelfDocument(ctx, fileName, data, mimeType, caption) error`)
- Produces: `worker.RecapWorker`, `worker.NewRecapWorker(...)`, `(*RecapWorker).Start(ctx)`, `(*RecapWorker).RunOnce(ctx)`

- [ ] **Step 1: Write failing tests in `internal/worker/recap_test.go`**

- `TestRecapWorkerFirstRunSeedsWithoutSending`: pada DB baru/lama yang belum punya key `last_*_recap`, `RunOnce` pertama mengisi seed ke periode selesai sebelumnya dan mengirim `0` dokumen.
- `TestRecapWorkerCatchUpAndDedupe`: maju waktu ke hari berikutnya (`00:05` atau `08:00` pagi simulasi PC baru nyala) dengan 1 order `COMPLETED` kemarin → `RunOnce` mengirim tepat 1 file `.xlsx` harian; panggilan `RunOnce` kedua di hari sama tidak mengirim ulang.
- `TestRecapWorkerSkipsZeroOrderPeriod`: maju waktu ke hari berikutnya tanpa order kemarin → `RunOnce` mengirim `0` dokumen, namun tetap meng-update `last_daily_recap`.
- `TestRecapWorkerRetriesOnSendFailure`: jika `SendSelfDocument` mengembalikan error, `last_daily_recap` tidak di-update sehingga `RunOnce` berikutnya mengirim ulang.
- `TestRecapWorkerWeeklyAndMonthlyBoundaries`: saat berganti ke Senin (mingguan) dan tanggal 1 (bulanan) dengan transaksi pada periode masing-masing, laporan mingguan dan bulanan ikut terkirim.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test -v ./internal/worker/...`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/worker/recap.go` dan wire ke `cmd/bot/main.go`**

- Implementasikan `RecapWorker` dengan `nowFn func() time.Time` (default `time.Now`) dan poll interval default `30 * time.Second`.
- Jalankan `recapWorker` bersama `failoverWorker` di `cmd/bot/main.go` dan tunggu keduanya berhenti rapi saat `ctx.Done()`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -v ./internal/worker/...`
Expected: PASS

---

### Task 5: Sinkronisasi `README.md`, `tests/smoke_test.go`, & Verifikasi Penuh (`AGENTS.md`)

**Files:**
- Modify: `README.md`
- Modify: `tests/smoke_test.go`

- [ ] **Step 1: Perbarui `README.md`**

Dokumentasikan fitur laporan penjualan `.xlsx` 3-tab (`Ringkasan`, `Detail Transaksi`, `Leaderboard` ganda), jadwal otomatis pukul `00:00` (harian/mingguan/bulanan + catch-up + skip jika 0 order), serta perbarui tabel perintah admin untuk `/rekap [harian|mingguan|bulanan]`.

- [ ] **Step 2: Perbarui `tests/smoke_test.go`**

- Implementasikan `SendDocument` & `SendSelfDocument` pada `mockWhatsApp` (simpan `FileName`, `DocBytes`, `Caption`).
- Tambahkan subtest `13_MultiPeriodRecapXLSXLeaderboardAndScheduler` yang menguji `/rekap`, `/rekap mingguan`, `/rekap bulanan`, validasi isi workbook `.xlsx` 3-tab, leaderboard ganda, serta `RecapWorker` catch-up & zero-order skip.

- [ ] **Step 3: Jalankan seluruh verifikasi wajib (`AGENTS.md`)**

Run:
1. `go test -v ./tests/...`
2. `go test -v ./...`
3. `go build -o bot.exe ./cmd/bot`

Expected: Seluruh test PASS dan `bot.exe` terkompilasi tanpa error.
