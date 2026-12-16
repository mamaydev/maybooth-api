# Skema basis data

Migrasi PostgreSQL untuk Maybooth API. Sprint 2 menambahkan skema katalog;
Sprint 3 menambahkan jenis `paper`; Sprint 5 menghubungkan katalog ke runtime
dan menambahkan tabel masukan serta seed katalog.

## Migrasi dan seed

| Berkas | Scope | Catatan |
| --- | --- | --- |
| `migrations/0001_catalog.sql` | Tabel `catalog_items`, constraint, dan indeks daftar terbit | Skema generik untuk `strip_design`, `filter`, dan `background`. Spec disimpan sebagai JSONB. |
| `migrations/0002_catalog_paper.sql` | Memperluas `catalog_items_kind_check` dengan `paper` | Warna kertas Sprint 3; tidak mengubah kolom, indeks, atau data. |
| `migrations/0003_feedback.sql` | Tabel `feedback_tickets` | Masukan anonim; tanpa kolom IP/User-Agent/cookie/token. |
| `seeds/0001_catalog_s5.sql` | Seed 36 item terbit | 12 desain strip, 4 kertas, 8 filter, 12 latar; idempoten untuk `(kind, slug)`. |

## Menerapkan migrasi dan seed

Jalankan berurutan pada database kosong dengan `ON_ERROR_STOP` agar kegagalan
langsung terlihat:

```sh
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0001_catalog.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0002_catalog_paper.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0003_feedback.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/seeds/0001_catalog_s5.sql
```

Tidak ada koneksi produksi pada sprint ini. Jangan menunjuk database bersama
atau produksi.

## Uji lokal dengan cluster sementara

```sh
tmp=$(mktemp -d)
initdb -D "$tmp/data" -A trust -U postgres
pg_ctl -D "$tmp/data" -o "-p 55432 -k $tmp" -l "$tmp/postgres.log" start
createdb -h "$tmp" -p 55432 -U postgres maybooth_test
export DATABASE_URL="postgres://postgres@127.0.0.1:55432/maybooth_test?sslmode=disable"
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0001_catalog.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0002_catalog_paper.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0003_feedback.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/seeds/0001_catalog_s5.sql
go test ./...
psql "$DATABASE_URL" -c '\d+ catalog_items' -c '\d+ feedback_tickets'
pg_ctl -D "$tmp/data" stop
rm -rf "$tmp"
```

`go test ./...` menjalankan uji integrasi PostgreSQL bila `DATABASE_URL`
diatur; tanpa variabel itu uji integrasi dilewati.

## Bentuk data

- `catalog_items.kind`: `strip_design`, `paper`, `filter`, atau `background`.
- `slug` unik per `kind`; hanya huruf kecil, angka, dan tanda hubung.
- `status`: `draft`, `published`, atau `archived`; endpoint katalog hanya
  mengirim `published`.
- `spec` wajib objek JSONB. Untuk `strip_design` mengikuti
  [spesifikasi template](../../docs/prd/template-spec.md); untuk `paper`,
  `filter`, dan `background` mengikuti kontrak look Sprint 3.
- `is_new` dan `sort_order` dipakai katalog untuk penanda "Baru" dan urutan
  tampil.
- `feedback_tickets`: `id`, `category` (`saran`/`bug`/`lainnya`), `message`
  1–1000 karakter, `contact` dan `media_reference` opsional maks 200 karakter,
  `status` default `new`, `created_at`.
