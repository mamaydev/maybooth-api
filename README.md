# Maybooth API

API Go `net/http` untuk Maybooth: liveness internal `GET /healthz`, katalog
publik `GET /api/v1/catalog`, masukan anonim `POST /api/v1/feedback`, dan room
online 2–4 orang Sprint 6 (`/api/v1/rooms` REST + WebSocket + media sementara).
Konteks workspace (bukan bagian repo ini): `docs/prd/api-contract.md` (§2 dan
§4), `docs/prd/sprint-5.md`, `docs/prd/sprint-6.md`, dan
`docs/prd/development.md`.

## Toolchain

- Go `1.27.5` (lihat `go.mod`)
- PostgreSQL `18.7` untuk katalog, masukan, dan metadata room (uji lokal/CI
  memakai cluster sementara; produksi belum disentuh sprint ini)
- Dependency: `github.com/jackc/pgx/v5` `v5.13.0` (MIT),
  `github.com/coder/websocket` `v1.8.16` (ISC, WebSocket room),
  `golang.org/x/text` `v0.45.0` (BSD-3-Clause, normalisasi NFC nama tampilan)

Tanpa `DATABASE_URL`, proses tetap hidup dan `/healthz` menjawab `200`;
`GET /api/v1/catalog`, `POST /api/v1/feedback`, dan seluruh endpoint
`/api/v1/rooms` mengembalikan `503` (`catalog_unavailable`,
`feedback_unavailable`, `room_unavailable`).

## Perintah

```sh
gofmt -l .          # harus kosong
go vet ./...
go test ./...       # uji integrasi PostgreSQL berjalan bila DATABASE_URL diatur
go test -race ./... # verifikasi Sprint 6 memakai race detector
go build ./...
go run ./cmd/api    # default 127.0.0.1:8080
./scripts/smoke.sh  # proses nyata + curl loopback
```

## Environment

| Variabel | Default | Kegunaan |
| --- | --- | --- |
| `HOST` | `127.0.0.1` | Alamat listen |
| `PORT` | `8080` | Port listen |
| `DATABASE_URL` | kosong | Koneksi PostgreSQL; rahasia hanya dari environment |
| `TRUSTED_PROXY_CIDRS` | kosong | CIDR proxy tepercaya untuk `X-Forwarded-For` |
| `FEEDBACK_RATE_LIMIT` | `5` | Batas permintaan masukan per jendela |
| `FEEDBACK_RATE_WINDOW` | `10m` | Panjang jendela rate limit (format durasi Go) |
| `PUBLIC_ORIGIN` | kosong | Origin web yang diizinkan untuk upgrade WebSocket room (mis. `http://127.0.0.1:4173`) |
| `ROOM_MEDIA_DIR` | `$TMPDIR/maybooth-room-media` | Direktori byte frame sementara (`rooms/<roomId>/<frameId>.jpg`); wajib writable |
| `ROOM_POLICY_VERSION` | `2026-12-16` | Versi kebijakan persetujuan room; menaikkannya memaksa consent ulang |
| `ROOM_WAITING_TTL` | `30m` | Batas room `waiting` sebelum `expired` |
| `ROOM_CAPTURE_WINDOW` | `30s` | Jendela unggah setelah `capture_at` sebelum `capture_incomplete` |
| `ROOM_MEDIA_TTL` | `15m` | Retensi media setelah `result_ready_at` (D-13 a) |
| `ROOM_CLEANUP_INTERVAL` | `30s` | Interval job pembersihan retensi/orphan (berjalan juga saat startup) |
| `ROOM_CREATE_RATE_LIMIT` / `ROOM_CREATE_RATE_WINDOW` | `5` / `10m` | Rate limit pembuatan room per IP |
| `ROOM_JOIN_RATE_LIMIT` / `ROOM_JOIN_RATE_WINDOW` | `20` / `1m` | Rate limit join per IP |
| `ROOM_JOIN_FAILURE_LIMIT` / `ROOM_JOIN_FAILURE_WINDOW` | `10` / `1m` | Rate limit kegagalan kode undangan per IP |
| `ROOM_FRAME_RATE_LIMIT` / `ROOM_FRAME_RATE_WINDOW` | `10` / `1m` | Rate limit unggah frame per anggota |
| `ROOM_EVENT_TICKET_RATE_LIMIT` / `ROOM_EVENT_TICKET_RATE_WINDOW` | `30` / `1m` | Rate limit tiket WebSocket per anggota |

## Kontrak

- `GET /healthz` → `200 {"status":"ok"}` (tidak bergantung database).
- `GET /api/v1/catalog` → hanya item `published`, envelope `schema_version: 1`,
  `renderer {strip_spec: 2, look_spec: 1}`, ETag/`304`, `503 catalog_unavailable`.
- `POST /api/v1/feedback` → JSON ketat, body maks 8.192 byte, `201`, galat
  `400/413/415/422/429/503`, rate limit 5 permintaan/10 menit per IP.
  Kontrak lengkap di `docs/prd/api-contract.md` §2.1–2.2.
- **Room Sprint 6** (kontrak lengkap di `docs/prd/api-contract.md` §4):
  - `POST /api/v1/rooms` (buat, `201` + token host sekali saja),
    `POST /api/v1/rooms/{id}/join`, `GET /api/v1/rooms/{id}` (snapshot),
    `DELETE /api/v1/rooms/{id}` (host menutup), `POST /api/v1/rooms/{id}/consent`,
    `PATCH /api/v1/rooms/{id}/settings` (host), `POST /api/v1/rooms/{id}/ready`,
    `POST /api/v1/rooms/{id}/start` (host), `POST /api/v1/rooms/{id}/frames`
    (raw JPEG/PNG ≤ 5 MiB + `Idempotency-Key`, dinormalisasi JPEG tanpa EXIF),
    `GET /api/v1/rooms/{id}/frames/{frameId}/content` (Bearer anggota, saat
    `result_available` dan sebelum `media_delete_at`),
    `POST /api/v1/rooms/{id}/events-ticket` (tiket sekali pakai 30 dtk).
  - WebSocket `GET /api/v1/rooms/{id}/events?ticket=…` mengirim snapshot awal
    lalu event ber-`seq` monoton (`participant.*`, `settings.updated`,
    `room.state_changed`, `frame.received`, `result.ready`) dan balasan
    `time_sync`. Hub disimpan di memori satu proses; state persisten di
    PostgreSQL sehingga reconnect memakai snapshot terbaru.
  - Token host/peserta acak ≥ 256 bit, hanya hash SHA-256 yang disimpan di
    database; dikirim via `Authorization: Bearer` dan tidak pernah di URL,
    WebSocket, atau log. Kode undangan 8 karakter ada di fragmen tautan web
    (`#kode=…`), bukan token.
  - Room boleh dimulai dengan anggota lebih sedikit dari kapasitas (minimal 2).
    `result_available` ditetapkan saat **semua anggota terdaftar** sudah
    mengunggah frame; slot sisa kapasitas dirender sebagai placeholder di
    klien. Semua frame tersimpan sebagai JPEG dinormalisasi di
    `ROOM_MEDIA_DIR/rooms/<roomId>/<frameId>.jpg`. Komposit strip dilakukan di
    klien masing-masing peserta (tidak ada objek hasil di server).
  - Job pembersihan startup + tiap `ROOM_CLEANUP_INTERVAL` menolak akses tepat
    pada batas (`room_expired`/`room_closed`/`media_expired`), menghapus berkas
    lalu baris room/anggota/frame/idempotensi, dan membersihkan berkas yatim
    setelah grace period 1 menit. Kegagalan diulang pada tick berikutnya.
  - Galat memakai envelope `{"error":{"code":"…","message":"…","details":{}}}`;
    kode mesin stabil ada di kontrak §4.6–4.7 (`room_full`,
    `room_already_started`, `room_expired`, `media_expired`, `consent_required`,
    `invalid_frame`, `room_unavailable`, dst.).
- Log permintaan hanya memakai allowlist field (`request_id`, `method`, `route`,
  `status`, `duration_ms`, `error_code`, nama field gagal, jumlah terhapus pada
  `room_cleanup`); nilai masukan, body, media, token, tiket, kode undangan, nama
  tampilan, IP, dan header rahasia tidak dicatat.

## Database

Migrasi ada di `db/migrations/` (`0001`–`0005`) dan seed di `db/seeds/`
(`0001_catalog_s5.sql` 36 item + `0002_catalog_s6_variant2.sql` varian 2 untuk
4 desain + `0003_catalog_s7.sql` 4 desain strip, 8 sampul, 6 latar video; total
54 item terbit). Envelope katalog S7 menambahkan `renderer.flipbook_cover_spec: 1`
dan `renderer.video_background_spec: 1` dengan jenis `flipbook_cover` dan
`video_background` (lihat `docs/prd/api-contract.md` §2.1). Lihat `db/README.md`
untuk menerapkan ke PostgreSQL sementara dan menjalankan uji integrasi.

## CI

Workflow pull request: `.github/workflows/ci.yml`, nama check
**`api / pr-verify`**. CI menyiapkan service container `postgres:18.7`,
menerapkan migrasi `0001`–`0005` + seed `0001`–`0003`, lalu menjalankan
`gofmt`, `go vet`, `go test` (termasuk uji integrasi room, WebSocket, retensi
jam, dan log), `go build`, dan smoke test HTTP loopback.

## Bukti Sprint 6

Bukti lokal (tidak di-commit) ada di workspace `.s6-evidence/`: log
`gofmt/vet/test -race/build`, e2e mock frontend, lima tes live terhadap API Go +
PostgreSQL sementara (alur 2/3/4, countdown P-05, putus jaringan AC-35, matriks
otorisasi/isolasi/sentinel, lifecycle AC-37), dan README pemetaan AC/CP.
