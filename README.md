# Maybooth API

Fondasi backend Sprint 0: satu proses Go `net/http` dengan liveness internal `GET /healthz`.

Konteks workspace (bukan bagian repo ini): `docs/prd/api-contract.md`,
`docs/prd/sprint-0.md`, dan `docs/prd/development.md`.

## Toolchain

- Go `1.27.5` (lihat `go.mod`)
- Tidak memerlukan PostgreSQL untuk menjalankan API pada S0–S4. Skema katalog S2
  dan jenis `paper` S3 ada di `db/` dan belum dipakai runtime; endpoint katalog
  S5 akan menghubungkan database.

## Perintah

```sh
gofmt -l .          # harus kosong
go vet ./...
go test ./...
go build ./...
go run ./cmd/api    # default 127.0.0.1:8080
./scripts/smoke.sh  # proses nyata + curl loopback
```

`HOST` dan `PORT` dapat diubah lewat environment. Default `127.0.0.1:8080`.

## Kontrak liveness

```http
GET /healthz
200 OK
Content-Type: application/json

{"status":"ok"}
```

Liveness hanya menyatakan proses HTTP dapat menjawab. Tidak ada klaim kesiapan
database, migrasi, atau layanan lain.

## CI

Workflow pull request: `.github/workflows/ci.yml`. Nama check yang akan diwajibkan:
**`api / pr-verify`**. Isinya: gerbang `gofmt`, `go vet`, `go test`, `go build`,
dan smoke test HTTP loopback.

Workflow ini belum dijalankan di GitHub pada Sprint 0 karena push/PR memerlukan
otorisasi terpisah. Perintah lokal di atas adalah padanan yang dijalankan CI.
