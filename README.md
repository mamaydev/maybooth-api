# Maybooth API

API Go `net/http` untuk Maybooth: liveness internal `GET /healthz`, katalog
publik `GET /api/v1/catalog`, dan masukan anonim `POST /api/v1/feedback`.
Konteks workspace (bukan bagian repo ini): `docs/prd/api-contract.md`,
`docs/prd/sprint-5.md`, dan `docs/prd/development.md`.

## Toolchain

- Go `1.27.5` (lihat `go.mod`)
- PostgreSQL `18.7` untuk endpoint katalog dan masukan (uji lokal/CI memakai
  cluster sementara; produksi belum disentuh sprint ini)
- Dependency: `github.com/jackc/pgx/v5` `v5.13.0` (MIT)

Tanpa `DATABASE_URL`, proses tetap hidup dan `/healthz` menjawab `200`;
`GET /api/v1/catalog` dan `POST /api/v1/feedback` mengembalikan `503`
(`catalog_unavailable`/`feedback_unavailable`).

## Perintah

```sh
gofmt -l .          # harus kosong
go vet ./...
go test ./...       # uji integrasi PostgreSQL berjalan bila DATABASE_URL diatur
go build ./...
go run ./cmd/api    # default 127.0.0.1:8080
./scripts/smoke.sh  # proses nyata + curl loopback
```

Environment:

| Variabel | Default | Kegunaan |
| --- | --- | --- |
| `HOST` | `127.0.0.1` | Alamat listen |
| `PORT` | `8080` | Port listen |
| `DATABASE_URL` | kosong | Koneksi PostgreSQL; rahasia hanya dari environment |
| `TRUSTED_PROXY_CIDRS` | kosong | CIDR proxy tepercaya untuk `X-Forwarded-For` |
| `FEEDBACK_RATE_LIMIT` | `5` | Batas permintaan masukan per jendela |
| `FEEDBACK_RATE_WINDOW` | `10m` | Panjang jendela rate limit (format durasi Go) |

## Kontrak

- `GET /healthz` → `200 {"status":"ok"}` (tidak bergantung database).
- `GET /api/v1/catalog` → hanya item `published`, envelope `schema_version: 1`,
  `renderer {strip_spec: 2, look_spec: 1}`, ETag/`304`, `503 catalog_unavailable`.
- `POST /api/v1/feedback` → JSON ketat, body maks 8.192 byte, `201`, galat
  `400/413/415/422/429/503`, rate limit 5 permintaan/10 menit per IP.
  Kontrak lengkap di `docs/prd/api-contract.md` §2.1–2.2.
- Log permintaan hanya memakai allowlist field (`request_id`, `method`, `route`,
  `status`, `duration_ms`, `error_code`, nama field gagal); nilai masukan, body,
  media, IP, dan header rahasia tidak dicatat.

## Database

Migrasi ada di `db/migrations/` dan seed katalog 36 item di
`db/seeds/0001_catalog_s5.sql`. Lihat `db/README.md` untuk menerapkan ke
PostgreSQL sementara dan menjalankan uji integrasi.

## CI

Workflow pull request: `.github/workflows/ci.yml`, nama check
**`api / pr-verify`**. CI menyiapkan service container `postgres:18.7`,
menerapkan migrasi + seed, lalu menjalankan `gofmt`, `go vet`, `go test`
(termasuk uji integrasi), `go build`, dan smoke test HTTP loopback.
