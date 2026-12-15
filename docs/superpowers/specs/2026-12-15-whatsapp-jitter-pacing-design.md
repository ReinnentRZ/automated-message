# Desain: Natural Chat Jitter & Global Pacing pada WhatsApp Client

## Tujuan & Latar Belakang
Mengurangi risiko deteksi pola otomatis / ban WhatsApp serta membuat perilaku balasan `aeris-bot` terasa lebih manusiawi. Saat ini `simulateTyping` di `internal/whatsapp/client.go` selalu mengetik statis selama `TYPING_DELAY_SECONDS` (default 2 detik) tanpa jeda baca, tanpa variasi panjang pesan, tanpa jarak pesan beruntun per chat, dan tanpa pembatasan burst lintas chat.

## Non-Goals & Batasan
- Tidak mengubah arsitektur sinkron `SendText`/`SendImage` menjadi async worker queue (Pendekatan B ditolak karena pemanggil membutuhkan `MessageID` dan `error` secara langsung untuk `AppendMessage` dan fallback `SendImage`).
- Tidak mengubah handler bisnis (`handler_customer.go`, `handler_supplier.go`), template, maupun alur *inbound-first*.
- Jitter & pacing tidak menggantikan faktor eksternal anti-ban (umur nomor, kestabilan IP/sesi, atau laporan pengguna), namun menghilangkan pola pengiriman robotik dari sisi klien.

## Pendekatan Terpilih (Pendekatan A — Terpusat di `whatsapp.Client`)
Seluruh logika jeda, simulasi mengetik dinamis, jarak antar-pesan per chat, dan pacing global dienkapsulasi di `internal/whatsapp/client.go` sehingga otomatis berlaku untuk semua jalur keluar (customer, grup supplier, dan `FailoverWorker`).

### Komponen Desain
1. **Jeda Baca (Pre-Typing Pause):**
   Sebelum mengirim `ChatPresenceComposing`, `Client` menunggu jeda acak `1.0s–2.5s` (menghormati `ctx.Done()`).
2. **Typing Dinamis + Jitter:**
   - Durasi dasar dihitung dari panjang teks dengan kecepatan ~14–18 karakter/detik, dibatasi minimal `2.5s` dan maksimal `9.0s`, diskalakan secara proporsional terhadap `TYPING_DELAY_SECONDS` (default `2s` = faktor `1.0x`), lalu diberi jitter acak `±30%`.
   - Untuk `SendImage`, durasi dihitung dari panjang `caption` ditambah jeda simulasi memilih media `2.0s–3.5s`.
   - Jika `TYPING_DELAY_SECONDS <= 0`, seluruh jeda typing/baca/per-chat dinonaktifkan (berguna untuk pengujian atau mode cepat).
3. **Jeda Pesan Beruntun Per-Chat:**
   `Client` mencatat waktu pengiriman terakhir per JID tujuan. Jika pesan berikutnya ke JID yang sama dikirim berdekatan (seperti sapaan + `FormPembelianTemplate`), ditambahkan jeda acak `2.0s–4.0s` sebelum memulai simulasi mengetik pesan berikutnya.
4. **Antrean / Pacing Global:**
   Satu gatekeeper global (`sync.Mutex` + `lastGlobalSend`) memastikan seluruh pengiriman keluar ke server WhatsApp (lintas customer, grup supplier, dan failover) berjarak minimal acak `500ms–1200ms` antar pengiriman.
5. **Jalur Internal (`SendSelfText`):**
   Tetap melewati pacing global agar aman terhadap koneksi WhatsApp, tetapi melewati jeda baca, jeda per-chat, dan simulasi typing agar notifikasi ke Self-Chat owner tetap cepat.

## Dokumentasi & Pengujian (Sesuai `AGENTS.md`)
- Perbarui `README.md` pada bagian fitur & konfigurasi terkait simulasi mengetik/jitter.
- Tambahkan unit test untuk kalkulasi durasi typing dinamis, jitter, per-chat spacing, dan global pacing serta pastikan `tests/smoke_test.go`, `go test -v ./...`, dan `go build -o bot.exe ./cmd/bot` lulus.
