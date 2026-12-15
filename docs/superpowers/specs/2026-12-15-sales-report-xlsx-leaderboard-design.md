# Desain: Laporan Penjualan Terjadwal (.xlsx), `/rekap` Multi-Periode, dan Leaderboard Pelanggan

## Tujuan & Latar Belakang
Pemilik toko membutuhkan visibilitas penjualan harian, mingguan, dan bulanan dalam bentuk file spreadsheet `.xlsx` yang rapi beserta daftar pelanggan langganan tetap (*leaderboard*). Saat ini `/rekap` di Self-Chat hanya menampilkan rekap teks hari berjalan tanpa file lampiran, tanpa rentang mingguan/bulanan, tanpa jadwal otomatis, dan tanpa leaderboard pelanggan.

## Non-Goals & Batasan
- Tidak membuat dashboard web atau integrasi Google Sheets API eksternal; distribusi laporan dilakukan via Self-Chat WhatsApp.
- Tidak mengubah skema tabel `orders` secara destruktif; seluruh data diambil dari kolom yang sudah ada (`created_at`, `status`, `sell_price`, `cost_price`, `customer_jid`, `customer_phone`, `app_name`, `duration`, `account_type`, `order_code`).
- Perhitungan omzet, modal, profit, dan peringkat leaderboard **hanya** menghitung order berstatus `COMPLETED` (order pending/batal/kosong tetap dihitung di ringkasan jumlah order per status).

## Pendekatan Terpilih (Pendekatan A — Worker Terjadwal Internal + `excelize` + `SendDocument`)
Menempatkan penjadwalan di dalam `bot.exe` melalui `RecapWorker` (selaras dengan `FailoverWorker` yang sudah ada), menambahkan kemampuan kirim dokumen pada `whatsapp.Client`, dan menghasilkan file `.xlsx` 3-sheet menggunakan `github.com/xuri/excelize/v2`.

### 1. Cakupan Periode & Jadwal Otomatis (`00:00`)
- **Timezone:** Menggunakan zona waktu lokal sistem (`time.Now().Location()`, di Indonesia `Asia/Jakarta` / WIB).
- **Harian:**
  - Jadwal otomatis: setiap hari pukul `00:00` merekap periode **kemarin** (`00:00:00` s/d `23:59:59` hari sebelumnya).
  - Manual `/rekap` atau `/rekap harian`: merekap **hari ini** berjalan (`00:00:00` hari ini s/d sekarang).
- **Mingguan:**
  - Jadwal otomatis: setiap **Senin pukul 00:00** merekap minggu kalender yang baru selesai (**Senin–Minggu** lalu).
  - Manual `/rekap mingguan`: merekap minggu berjalan (**Senin minggu ini** s/d sekarang).
- **Bulanan:**
  - Jadwal otomatis: setiap **tanggal 1 pukul 00:00** merekap **bulan kalender lalu** (tanggal 1 s/d akhir bulan lalu).
  - Manual `/rekap bulanan`: merekap bulan berjalan (**tanggal 1 bulan ini** s/d sekarang).
- **Catch-Up Saat Bot Sempat Mati:** Jika bot sempat mati saat pukul `00:00` dan baru menyala kemudian, `RecapWorker` **langsung mengirim susulan laporan** untuk periode yang baru selesai (kemarin / minggu lalu / bulan lalu) yang belum tercatat terkirim.
- **Anti-Duplikat & First-Run Seed:** Menyimpan penanda pengiriman terakhir per tipe periode di SQLite (`bot_settings`: `last_daily_recap = YYYY-MM-DD`, `last_weekly_recap = YYYY-Www`, `last_monthly_recap = YYYY-MM`) sehingga laporan tidak terkirim dua kali saat restart. Pada first-run (saat key belum ada sama sekali di database), `RecapWorker` menginisialisasi penanda ke periode selesai sebelumnya agar tidak mengirim laporan historis lama pada peluncuran pertama.
- **Periode Kosong (`0` Transaksi):** Pada pengiriman terjadwal, jika `TotalOrdersCount == 0`, bot **tidak mengirim pesan maupun file apapun** ke Self-Chat, namun tetap menandai periode tersebut sebagai sudah diproses di SQLite. *(Perintah manual `/rekap` tetap membalas seperti biasa meskipun 0 order).*

### 2. Query Database (`internal/database/repository.go`)
- `GetRecapByRange(ctx, start, end time.Time) (*PeriodRecap, error)`: agregasi jumlah order per status (`Total`, `Completed`, `Pending`, `OutOfStock`, `Cancelled`), `TotalRevenue`, `TotalCost`, dan `TotalProfit`.
- `ListOrdersByRange(ctx, start, end time.Time) ([]Order, error)`: seluruh order pada rentang waktu terkait (diurutkan kronologis) untuk tab `Detail Transaksi`.
- `GetCustomerLeaderboards(ctx, start, end time.Time, limit int) (*CustomerLeaderboards, error)`:
  - Menghitung hanya order `status = 'COMPLETED'` dalam rentang `[start, end)` yang dikelompokkan per pelanggan (`customer_jid`).
  - Menghasilkan **2 daftar** (default `limit = 10` per daftar):
    1. **Top Frekuensi Order:** diurutkan `order_count DESC, total_spend DESC`.
    2. **Top Nominal Belanja:** diurutkan `total_spend DESC, order_count DESC`.
  - Menyertakan `customer_jid`, `customer_phone` (jika ada), `order_count`, `total_spend`, dan `last_order_at`.

### 3. Struktur File `.xlsx` (`internal/report/xlsx.go`)
Satu file `.xlsx` per laporan (mis. `Rekap-Harian-2026-12-15.xlsx`) dengan **3 tab/sheet**:
1. **`Ringkasan`:** Nama toko, tipe periode, rentang tanggal, ringkasan jumlah order per status, Total Omzet, Total Modal, dan Estimasi Profit (format Rupiah).
2. **`Detail Transaksi`:** Tabel seluruh order pada periode tersebut (`Tanggal`, `OrderCode`, `No HP / JID`, `Produk`, `Durasi`, `Tipe`, `Harga Jual`, `Modal`, `Profit`, `Status`). Nomor HP/JID disimpan sebagai string agar tidak berubah menjadi notasi ilmiah di Excel. Untuk order non-`COMPLETED` (`PENDING`, `OUT_OF_STOCK`, `CANCELLED`), kolom `Harga Jual`, `Modal`, dan `Profit` diisi `0` agar penjumlahan kolom di Excel selalu cocok persis dengan angka pada tab `Ringkasan`.
3. **`Leaderboard`:** Dua tabel dalam satu sheet (untuk periode laporan yang sama):
   - Tabel A: **Top 10 Pelanggan Paling Sering Order** (`Rank`, `No HP`, `JID`, `Order Selesai`, `Total Belanja`, `Terakhir Beli`).
   - Tabel B: **Top 10 Pelanggan Nominal Belanja Tertinggi** (`Rank`, `No HP`, `JID`, `Total Belanja`, `Order Selesai`, `Terakhir Beli`).

### 4. Pengiriman WhatsApp & Perintah Admin (`internal/whatsapp/`)
- Tambah `SendDocument(ctx, to types.JID, fileName string, data []byte, mimeType, caption string) (types.MessageID, error)` dan `SendSelfDocument(ctx, fileName string, data []byte, mimeType, caption string) error` pada `WhatsAppSender` & `whatsapp.Client` (menggunakan `whatsmeow.MediaDocument` + `waE2E.DocumentMessage`, tetap melewati `WaitGlobalSlot` dan `sendMessageWithPreRegister`).
- Perintah `/rekap` di Self-Chat:
  - `/rekap` atau `/rekap harian` → kirim ringkasan teks + file `.xlsx` hari ini (plus ringkasan Top 3 kedua leaderboard di teks caption/balasan).
  - `/rekap mingguan` → kirim ringkasan teks + file `.xlsx` minggu berjalan.
  - `/rekap bulanan` → kirim ringkasan teks + file `.xlsx` bulan berjalan.
- Perintah `/menu` diperbarui untuk mencantumkan opsi `/rekap [harian|mingguan|bulanan]`.

### 5. Keputusan yang Diserahkan ke Builder
- Styling visual `.xlsx` (warna header, lebar kolom otomatis, format angka `#,#0`).
- Detail interval polling `RecapWorker` (misal cek setiap 30–60 detik apakah jam sudah melewati `00:00` untuk tanggal kemarin yang belum dikirim).
- Nama tabel/key state dedup di SQLite (`bot_settings` atau `recap_history`).

## Dokumentasi & Pengujian (`AGENTS.md`)
- Perbarui `README.md` pada bagian fitur laporan terjadwal, format `.xlsx`, leaderboard, dan daftar perintah `/rekap`.
- Perbarui mock `WhatsAppSender` di `tests/smoke_test.go` (implementasi `SendDocument` / `SendSelfDocument`) serta tambahkan skenario smoke test untuk rekap multi-periode, leaderboard ganda, dan validitas file `.xlsx`.
- Jalankan `go test -v ./tests/...`, `go test -v ./...`, dan `go build -o bot.exe ./cmd/bot`.
