# WhatsApp Digital Reseller Bot (`aeris-bot`)

Bot otomatisasi WhatsApp **white-label** berbasis **Go**, **`whatsmeow`**, **SQLite (WAL mode)**, dan **Google Gemini API (`gemini-3.5-flash-lite`)** untuk mengelola transaksi reseller akun digital secara end-to-end — dapat disesuaikan mereknya untuk toko mana pun melalui `STORE_NAME` dan `CATALOG_URL`.

---

## Arsitektur & Fitur Utama

### 1. White-Label & Interactive Web Setup Wizard
- **White-Label Dinamis**: Seluruh sapaan CS AI, link website katalog, header `/menu`, `/rekap`, konfirmasi pembayaran, dan ucapan terima kasih menggunakan `STORE_NAME` & `CATALOG_URL` dari `.env`.
- **Web Setup Wizard First-Run (`internal/setup/wizard.go`)**: Jika pengguna baru melakukan `git clone` dan langsung menjalankan bot tanpa membuat `.env` manual (`GEMINI_API_KEY` atau `WA_PHONE_NUMBER` kosong), bot otomatis membuka **Web Setup Wizard di `http://localhost:8080`** untuk mengisi identitas toko, API Key, nomor WA, upload gambar QRIS (`assets/qris.jpg`), membuat `.env`, dan menampilkan **Pair Code 8 Digit** langsung di browser.

### 2. Customer Service AI Kontekstual & Short-Term Memory
- **Memori Percakapan Singkat (`internal/whatsapp/memory.go`)**: Menyimpan hingga **100 pesan terakhir** (50 pasang chat Pelanggan & Admin) per `customerJID` berbasis `sync.Map` dengan mutex per pelanggan dan **TTL 6 jam** (otomatis reset setelah 6 jam tidak aktif atau saat order berstatus `COMPLETED`).
- **Klasifikasi 4 Intent (`internal/gemini/parser.go`)**:
  - `GREETING`: Membalas sapaan ramah lalu mengirimkan `FormPembelianTemplate` kosong siap isi.
  - `QUESTION`: Menjawab pertanyaan/obrolan produk maupun reaksi singkat lanjutan (seperti `"maksudnya?"`, `"kok bisa kosong?"`) secara nyambung dengan riwayat chat tanpa memaksa mengirim formulir dan tanpa memicu ulang `SUBMIT_FORM`, mengacu ketat pada katalog SQLite (anti-halusinasi harga & tidak pernah membocorkan mekanisme supplier/modal).
  - `REQUEST_FORM`: Mengirimkan pengantar singkat beserta `FormPembelianTemplate` kosong saat pelanggan meminta format order.
  - `SUBMIT_FORM`: **Hanya** dipilih jika pesan terbaru itu sendiri benar-benar berisi formulir pembelian terisi (minimal aplikasi & durasi), lalu diekstrak dan divalidasi sebelum cek stok.
- **Rujukan Katalog Resmi Website**: Ketika pelanggan meminta katalog lengkap atau pricelist (`"lihat katalog"`, `"list harga"`, `"ada aplikasi apa aja?"`), bot mengarahkan dengan ramah ke website katalog resmi (`CATALOG_URL`) agar chat tetap ringkas. Jika pelanggan menanyakan aplikasi spesifik, bot menjawab akurat dari katalog SQLite sekaligus menyertakan link `CATALOG_URL`.

### 2. State Machine Transaksi End-to-End
Alur status order di tabel `orders` (`internal/database/repository.go`):

```text
VALIDATING_FORM
  └─> CHECKING_STOCK
        ├─(semua grup kosong / timeout)──> OUT_OF_STOCK
        └─(admin grup balas READY)──────> AWAITING_CUST_PAYMENT
                                            └─(kirim gambar bukti bayar)─> VERIFYING_PAYMENT
                                                  └─(Vision valid)────────> DM_ADMIN_ORDERED
                                                                              ├─(perlu tf modal)─> AWAITING_MANUAL_PAY
                                                                              │                      └─(owner manual DM)─> AWAITING_DELIVERY
                                                                              └─(akun dikirim)──────────────────────────> COMPLETED
```
*(Tersedia juga status terminal `CANCELLED`.)*

### 3. Dynamic Supplier Failover, Penanganan 0 Grup & Stealth Out-of-Stock
- **Penanganan Jika Belum Ada Grup Terdaftar (`0` Grup Aktif)**: Jika ada formulir valid masuk saat tabel `supplier_groups` masih kosong, bot tetap bersikap ramah kepada pelanggan (*"pesanan sudah diterima dan sedang dicek terlebih dahulu"*) tanpa menyebut stok kosong atau supplier, sekaligus mengirim `PERINGATAN` ke Self-Chat pemilik agar mendaftarkan grup via `/tambahgrup`.
- **Kalimat Stok Kosong Tetap Stealth**: Jika seluruh grup supplier telah dicoba dan stok memang kosong/timeout, balasan ke pelanggan memakai kalimat toko mandiri (*"sedang kosong / full slot ya"*) tanpa pernah menyebut kata `"supplier"`.
- **Verifikasi Admin Grup**: Pesan di grup supplier terdaftar hanya diproses jika pengirim memiliki status `IsAdmin` atau `IsSuperAdmin` melalui `GetGroupInfo`.
- **Failover Worker (`internal/worker/failover.go`)**: Ticker setiap **30 detik** mengecek order `CHECKING_STOCK` yang melewati timeout (default **5 menit**), mencatat log `TIMEOUT` ke `supplier_response_logs`, lalu memindahkan cek stok ke grup prioritas berikutnya.
- **Dynamic Ranking (`GetRankedSupplierGroups`)**: Memprioritaskan grup supplier berdasarkan *rolling average* waktu respons admin **3–4 hari terakhir**.

### 4. Verifikasi Pembayaran Multimodal Vision
- Setelah stok `READY`, bot mengirim `assets/qris.jpg` beserta nota statis `BuildNotaTagihan` (`Cᥣιᥒgg - Cᥣᥲᥒgg`).
- Saat pelanggan mengirim gambar bukti transfer, `VerifyPaymentReceipt` (`gemini-3.5-flash-lite`) memvalidasi bahwa gambar adalah struk asli berstatus berhasil dan nominalnya persis sama dengan `sell_price` produk di SQLite.
- Jika valid, bot mengirim `TemplatePaymentSuccess` (`ρᥱmbᥲყᥲrᥲᥒ tᥱrᥣᥲh bᥱrhᥲsιᥣ`) dan melanjutkan order ke supplier.

### 5. Stealth Reseller Isolation & Anti-Bubble Debounce
- **Isolasi Identitas (`BuildStealthSupplierOrderForm`)**: Saat memesan ke DM `target_admin_jid`, nomor HP pelanggan, `sell_price`, dan bukti transfer pelanggan tidak pernah dibocorkan (nominal disesuaikan ke `cost_price`).
- **DM Session Locking**: Kolom `active_order_id` pada `supplier_admins` mengunci sesi DM admin agar order yang berjalan paralel tidak saling bertabrakan.
- **Anti-Bubble Debounce (4 detik)**: Pesan beruntun yang terpotong-potong dari admin supplier di DM digabungkan selama 4 detik sebelum diekstrak oleh Gemini (`email`, `password`, `notes`, `is_delivered`).

### 6. Auto-Pause Pintar & Filter False-Positive
- **Pre-Registrasi Message ID (Anti-Race Condition)**: Sebelum mengirim pesan ke jaringan WhatsApp (`SendText`/`SendImage`), `client.go` men-generate `MessageID` terlebih dahulu via `GenerateMessageID()`, menyimpannya ke cache in-memory `sync.Map` (TTL 5 menit) sekaligus tabel SQLite `bot_sent_messages`, lalu mengirimnya dengan `SendRequestExtra{ID: msgID}`. Pantulan event `IsFromMe == true` dari server WhatsApp selalu langsung dikenali sebagai pesan bot.
- **Auto-Pause 60 Menit (Hanya Chat Pribadi)**: Jika pemilik toko membalas chat pribadi secara manual (`!IsGroup && IsFromMe == true` di luar `bot_sent_messages`), bot otomatis menjeda respons otomatis pada `ChatJID` tersebut selama **60 menit**. Aktivitas di grup supplier (`@g.us`) tidak pernah memicu Auto-Pause.
- **Filter Event Sistem & Konten Kosong**: Pesan tanpa konten teks/media nyata (`ProtocolMessage`, `SenderKeyDistributionMessage`, `ReactionMessage`, atau payload kosong) otomatis diabaikan sebelum evaluasi `IsFromMe`.
- **Silent Listening**: Jika pemilik masuk ke DM admin supplier untuk transfer modal manual, status order otomatis berpindah ke `AWAITING_DELIVERY` dan bot tetap mendengarkan secara senyap hingga akun dikirimkan supplier untuk diteruskan ke pelanggan.
- **Filter History Sync & Note to Self (`@lid`)**: Pesan lama hasil History Sync WhatsApp (>30 detik sebelum bot startup) serta obrolan pribadi ke Note to Self (`@lid`) diabaikan dari mekanisme Auto-Pause, sementara perintah admin (`/...`) tetap diproses.
- **Laporan Penjualan Terjadwal `.xlsx` (00:00) & Leaderboard Pelanggan**: `RecapWorker` otomatis mengirim laporan Excel 3-tab (`Ringkasan`, `Detail Transaksi`, dan `Leaderboard` ganda: *Top 10 Paling Sering Order* & *Top 10 Nominal Belanja Tertinggi*) ke Self-Chat setiap pukul `00:00` untuk rekap harian (kemarin), mingguan (Senin `00:00`), dan bulanan (tanggal 1 `00:00`). Mendukung *catch-up* otomatis jika bot sempat mati, anti-duplikat berbasis `bot_settings`, serta tidak mengirim apa pun jika periode tersebut memiliki `0` transaksi.
- **Simulasi Mengetik Dinamis, Jitter & Global Pacing (Anti-Ban)**: Sebelum membalas, bot menunggu jeda baca acak (`1.0s–2.5s`), mengirim `ChatPresenceComposing` secara proporsional terhadap panjang teks (`2.5s–9.0s` dengan jitter `±30%`, ditambah `2.0s–3.5s` untuk media/gambar), menjaga jarak pesan beruntun per chat (`2.0s–4.0s`), serta mengantrekan seluruh pengiriman keluar lewat *global pacing* (`500ms–1200ms`). Laporan internal ke Self-Chat (`SendSelfText`) tetap cepat tanpa jeda typing sambil menghormati pacing global. Set `TYPING_DELAY_SECONDS=0` untuk menonaktifkan jeda typing.

### 7. Keamanan & Anti-Fraud (`Security Hardening`)
- **Anti-Replay Bukti Pembayaran (`payment_receipt_hashes`)**: Setiap gambar bukti transfer yang tervalidasi di-hash menggunakan **SHA-256** dan diklaim secara atomik di tabel `payment_receipt_hashes`, sehingga screenshot transfer lama tidak dapat dipakai ulang (*replay attack*) pada order baru.
- **Audit Multimodal Vision Ketat**: `VerifyPaymentReceipt` menolak tangkapan layar yang buram, terpotong, hasil suntingan, masih berstatus pending/gagal, atau nominalnya tidak persis sama dengan `sell_price`.
- **Auto-Retry Gemini & Anti-Halusinasi QRIS**: Panggilan Gemini API otomatis melakukan *retry* hingga 2x pada error sementara (`503 UNAVAILABLE` / `429 RESOURCE_EXHAUSTED`), membalas dengan pesan ramah bila tetap gagal tanpa mencemari memori chat, serta memblokir balasan AI yang menjanjikan pengiriman QRIS apabila belum ada order aktif di SQLite.
- **Anti-Prompt Injection & Isolasi Harga DB**: `SellPrice` dan `CostPrice` pada order & nota QRIS **mutlak** diambil dari SQLite (`products`), tidak pernah dari input form pelanggan maupun tebakan AI; *system prompt* menolak instruksi injeksi pelanggan.
- **Otorisasi Ketat & Privasi Log**: Perintah admin (`/menu`, `/tambahproduk`, `/rekap`, dll.) hanya diproses jika `IsFromMe == true` di Self-Chat pemilik toko; pesan grup supplier hanya diterima dari admin grup terverifikasi (`GetGroupInfo`); dan nomor HP/JID pada log terminal disamarkan via `MaskJID`.
- **Fail-Fast Config & Git Hygiene**: Startup otomatis gagal aman jika `GEMINI_API_KEY` kosong atau `assets/qris.jpg` belum tersedia, serta `.gitignore` memblokir `.env`, `data/`, `*.db*`, dan binary hasil build.

### 8. Katalog Lengkap 12 Aplikasi Digital (115 Varian)
Database SQLite otomatis melakukan *seeding* idempoten (`INSERT OR IGNORE`) untuk 12 kategori aplikasi berikut:
1. **Canva Prem** (Member & Designer: 1 Hari s/d 1 Tahun)
2. **Picsart** (Sharing & Private: 1 Hari s/d 1 Bulan)
3. **Netflix** (Sharing 1p1u, Sharing 1p2u, Semi Private, Private)
4. **Vidio Platinum** (Sharing & Private: Mobile, TV Only, All Device)
5. **Disney** (Plan Basic & Plan Premium 3u–6u)
6. **Viu Prem** (Private Biasa, Viu+, Anti Limit 1 Hari s/d 1 Tahun)
7. **CapCut** (Sharing & Private: 1 Hari s/d 1 Bulan)
8. **Prime** (Sharing, Sharing 2u/3u, Private bergaransi)
9. **iQIYI** (Sharing Standar, Sharing Premium/Anlim, Private Std/Anlim)
10. **LokLok** (Sharing Basic/Standar, Private Dasar/Std)
11. **WeTV** (Sharing & Private: 1 Bulan & 3 Bulan)
12. **HBO** (Sharing & Private: Plan Std / Ultimate / Anlim)

---

## Struktur Direktori Proyek

```text
aeris-bot/
├── cmd/
│   └── bot/
│       └── main.go                  # Entry point, wiring komponen & graceful shutdown
├── internal/
│   ├── config/
│   │   ├── config.go                # Loader .env white-label, validasi fail-fast & sanitasi nomor
│   │   └── config_test.go           # Unit test konfigurasi & fail-fast check
│   ├── database/
│   │   ├── sqlite.go                # SQLite WAL, migrasi skema & seeding 115 produk
│   │   ├── repository.go            # Query order, katalog, dynamic ranking, pause, rekap, hash
│   │   └── repository_test.go       # Unit test DB, seeding, ranking & catalog CRUD
│   ├── gemini/
│   │   ├── client.go                # Wrapper google.golang.org/genai + white-label branding
│   │   └── parser.go                # ParseCustomerMessage, ClassifySupplierMessage, VerifyPaymentReceipt
│   ├── setup/
│   │   └── wizard.go                # Interactive Web Setup Wizard (:8080) & generator .env
│   ├── whatsapp/
│   │   ├── client.go                # Koneksi whatsmeow, PairPhone 8-digit, media, group & presence
│   │   ├── router.go                # Pemisahan jalur chat, filter history sync, debounce & admin commands
│   │   ├── handler_customer.go      # Alur CS kontekstual, validasi form & bukti bayar
│   │   ├── handler_supplier.go      # Cek stok grup, failover & delivery DM admin
│   │   ├── memory.go                # Short-term chat memory (sync.Map, 100 pesan, TTL 6 jam)
│   │   ├── templates.go             # Konstanta template statis & helper Stealth Reseller
│   │   ├── memory_test.go           # Unit test batas 100 pesan, TTL & konkurensi memori
│   │   ├── router_test.go           # Unit test filter History Sync & Note to Self (@lid)
│   │   └── templates_test.go        # Unit test template formulir kosong & isolasi stealth
│   └── worker/
│       └── failover.go              # Background ticker 30s untuk failover stok timeout
├── tests/
│   └── smoke_test.go                # End-to-End Smoke Test suite terpusat (SQLite :memory:)
├── assets/
│   ├── .gitkeep
│   ├── README.md                    # Panduan penempatan QRIS toko
│   └── qris.jpg                     # Gambar QRIS resmi toko (diabaikan oleh .gitignore)
├── data/
│   ├── .gitkeep
│   ├── store.db                     # Database transaksi & katalog SQLite (runtime, diabaikan Git)
│   └── session.db                   # Database sesi login whatsmeow (runtime, diabaikan Git)
├── .env.example                     # Template konfigurasi white-label terdokumentasi
├── .gitignore
├── AGENTS.md                        # Aturan engineering, sinkronisasi README & smoke test
├── Dockerfile                       # Multi-stage Docker build (golang:1.22-alpine -> alpine:latest)
├── docker-compose.yml               # Orchestration container + volume ./data & ./assets + port 8080
├── go.mod
└── go.sum
```

---

## Panduan Instalasi & Konfigurasi

### Prasyarat
- **Go 1.22+** (atau gunakan **Docker / Docker Compose** tanpa perlu menginstal Go & GCC di host).
- **Compiler GCC & CGO aktif (`CGO_ENABLED=1`)** — dibutuhkan oleh driver `github.com/mattn/go-sqlite3` bila build lokal.
- **API Key Google Gemini** dari [Google AI Studio](https://aistudio.google.com/).

### Opsi A: Instalasi Cepat via `git clone` + Interactive Web Setup Wizard (Direkomendasikan)
1. Clone repositori dan masuk ke direktori proyek:
   ```bash
   git clone https://github.com/username/aeris-bot.git
   cd aeris-bot
   ```
2. Langsung jalankan bot (tanpa perlu membuat `.env` manual):
   ```powershell
   $env:CGO_ENABLED="1"
   go run ./cmd/bot
   ```
   *(Atau build terlebih dahulu: `go build -o bot.exe ./cmd/bot` lalu jalankan `.\bot.exe`.)*
3. Karena `GEMINI_API_KEY` / `WA_PHONE_NUMBER` belum diatur, bot otomatis menjalankan **Interactive Web Setup Wizard**. Buka **`http://localhost:8080`** di browser Anda.
4. Isi form setup di browser (**Nama Toko**, **Link Katalog**, **Gemini API Key**, **Nomor WA Bot `628xxx`**, dan **Upload Gambar QRIS**), lalu klik **Simpan Konfigurasi & Minta Pair Code**.
5. Wizard akan membuat `.env` dan `assets/qris.jpg` secara otomatis lalu menampilkan **Pair Code 8 Digit** langsung di layar web. Buka WhatsApp di HP Anda -> **Perangkat Tertaut** -> **Tautkan Perangkat** -> **Tautkan dengan nomor telepon saja**, lalu masukkan kode tersebut.
6. Begitu terhubung, Setup Wizard otomatis menutup server port `8080` dan bot langsung beroperasi.

### Opsi B: Deploy Menggunakan Docker & Docker Compose
1. Pastikan **Docker** dan **Docker Compose** terpasang, lalu jalankan di root repositori:
   ```bash
   docker compose up -d --build
   ```
2. Jika belum memiliki `.env`, buka **`http://localhost:8080`** untuk menyelesaikan Setup Wizard langsung di browser (volume `./data` dan `./assets` otomatis dipersistensikan di host).
   *(Jika ingin konfigurasi manual sebelum start: salin `.env.example` menjadi `.env`, isi seluruh variabel, simpan gambar QRIS di `assets/qris.jpg`, lalu jalankan `docker compose up -d --build`.)*

### Opsi C: Konfigurasi Manual (`.env`)
Salin `.env.example` menjadi `.env`:
```powershell
Copy-Item .env.example .env
```
Lengkapi variabel utama di `.env`:
- `STORE_NAME` — Nama toko Anda (white-label).
- `CATALOG_URL` — Link katalog website toko Anda.
- `GEMINI_API_KEY` — API Key Google Gemini.
- `GEMINI_MODEL` — Default `gemini-3.5-flash-lite`.
- `WA_PHONE_NUMBER` — Nomor WhatsApp bot (`628xxx` tanpa `+` atau spasi).
- `DB_PATH` — Default `data/store.db`.
- `WA_SESSION_DB_PATH` — Default `data/session.db`.
- `QRIS_IMAGE_PATH` — Default `assets/qris.jpg` (file gambar QRIS wajib tersedia).
- `SETUP_PORT` — Default `8080`.

---

## Daftar Perintah Admin (Self-Chat / Note to Self)

Kirim perintah berikut ke chat nomor Anda sendiri (**Note to Self** / **Self-Chat**, baik melalui `@s.whatsapp.net` maupun `@lid`):

| Perintah | Deskripsi | Contoh Penggunaan |
| :--- | :--- | :--- |
| `/menu` atau `/help` | Menampilkan daftar seluruh perintah admin beserta contoh formatnya. | `/menu` |
| `/katalog` | Menampilkan seluruh produk aktif beserta `sell_price` & `cost_price` dari SQLite. | `/katalog` |
| `/tambahproduk` | Menambahkan atau memperbarui produk (*upsert*) ke tabel `products`. | `/tambahproduk Spotify \| 1 Bulan \| Individual \| 25000 \| 12000` |
| `/updateharga` | Mengubah harga jual (`sell_price`) produk yang sudah ada. | `/updateharga Canva Prem \| 1 Tahun \| Member \| 38000` |
| `/hapusproduk` | Menonaktifkan produk dari katalog (`is_active = 0`). | `/hapusproduk Netflix \| 1 Hari \| Sharing 1p1u` |
| `/importkatalog` | Mengimpor massal daftar produk via dokumen CSV (`Nama,Durasi,Tipe,HargaJual,HargaModal`). | Kirim file `.csv` dengan caption `/importkatalog` |
| `/listgrup` | Menampilkan daftar seluruh grup WhatsApp yang diikuti bot beserta `GroupJID`-nya. | `/listgrup` |
| `/tambahgrup` | Mendaftarkan atau memperbarui grup supplier ke tabel `supplier_groups`. | `/tambahgrup 120363000000@g.us \| Supplier Utama \| 1` |
| `/rekap` | Mengirim ringkasan teks + Top 3 leaderboard + file Excel `.xlsx` 3-tab (`Ringkasan`, `Detail Transaksi`, `Leaderboard`) untuk periode harian, mingguan, atau bulanan. | `/rekap`, `/rekap mingguan`, `/rekap bulanan` |
| `/pending` | Menampilkan daftar seluruh order yang masih aktif beserta status state machine-nya. | `/pending` |
| `/resume` | Menghapus status `auto-pause` pada nomor chat agar bot kembali merespons otomatis. | `/resume 6281234567890` atau `/resume 081234567890` |

---

## Panduan Pengujian (Smoke Test)

Proyek dilengkapi suite End-to-End Smoke Test terpusat di [`tests/smoke_test.go`](tests/smoke_test.go) yang menggunakan **in-memory SQLite (`:memory:`)** serta mock `WhatsAppSender` dan `GeminiClient`, sehingga aman dijalankan kapan saja tanpa mengubah database runtime atau mengirim pesan WhatsApp sungguhan.

- Jalankan End-to-End Smoke Test (14 skenario lengkap):
  ```powershell
  $env:CGO_ENABLED="1"
  go test -v ./tests/...
  ```
- Jalankan seluruh unit test & smoke test di semua package:
  ```powershell
  $env:CGO_ENABLED="1"
  go test -v ./...
  ```
- Cek static analysis sebelum build:
  ```powershell
  go vet ./...
  ```
