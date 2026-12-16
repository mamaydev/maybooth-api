# Skema basis data

Migrasi PostgreSQL untuk Maybooth API. Sprint 2 hanya menambahkan skema katalog;
tidak ada endpoint katalog dan proses API belum terhubung ke database.

## Migrasi

| Berkas | Scope | Catatan |
| --- | --- | --- |
| `migrations/0001_catalog.sql` | Tabel `catalog_items`, constraint, dan indeks daftar terbit | Skema generik untuk `strip_design`, `filter`, dan `background`. Spec disimpan sebagai JSONB. |

## Menerapkan migrasi

Jalankan berurutan pada database kosong dengan `ON_ERROR_STOP` agar kegagalan
langsung terlihat:

```sh
psql -v ON_ERROR_STOP=1 -d maybooth -f db/migrations/0001_catalog.sql
```

Tidak ada koneksi produksi pada sprint ini. Migrasi diuji pada cluster
PostgreSQL sementara; jangan menunjuk database bersama atau produksi.

## Uji lokal dengan cluster sementara

```sh
tmp=$(mktemp -d)
initdb -D "$tmp/data" -A trust -U postgres
pg_ctl -D "$tmp/data" -o "-p 55432 -k $tmp" -l "$tmp/postgres.log" start
createdb -h "$tmp" -p 55432 -U postgres katalog_test
psql -h "$tmp" -p 55432 -U postgres -d katalog_test \
  -v ON_ERROR_STOP=1 -f db/migrations/0001_catalog.sql
psql -h "$tmp" -p 55432 -U postgres -d katalog_test -c '\d+ catalog_items'
pg_ctl -D "$tmp/data" stop
rm -rf "$tmp"
```

## Bentuk data

- `kind` membatasi jenis item: `strip_design`, `filter`, atau `background`.
- `slug` unik per `kind`; hanya huruf kecil, angka, dan tanda hubung.
- `status` bernilai `draft`, `published`, atau `archived`.
- `spec` wajib objek JSONB. Untuk `strip_design`, isinya mengikuti
  [spesifikasi template](../../docs/prd/template-spec.md).
- `is_new` dan `sort_order` dipakai katalog untuk penanda "Baru" dan urutan
  tampil.
- `updated_at` diisi aplikasi saat update; belum ada trigger pada S2.

Endpoint, ETag, dan filter status terbit tetap scope Sprint 5.
