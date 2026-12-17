# Skema basis data

Migrasi PostgreSQL untuk Maybooth API. Sprint 2 menambahkan skema katalog;
Sprint 3 menambahkan jenis `paper`; Sprint 5 menghubungkan katalog ke runtime
dan menambahkan tabel masukan serta seed katalog; Sprint 6 menambahkan tabel
room online 2–4 orang dan seed varian strip kapasitas 2; Sprint 7 menambahkan
jenis `flipbook_cover` dan `video_background` beserta seed 8 sampul, 6 latar
video, dan 4 desain strip baru (total 16 desain).

## Migrasi dan seed

| Berkas | Scope | Catatan |
| --- | --- | --- |
| `migrations/0001_catalog.sql` | Tabel `catalog_items`, constraint, dan indeks daftar terbit | Skema generik untuk `strip_design`, `filter`, dan `background`. Spec disimpan sebagai JSONB. |
| `migrations/0002_catalog_paper.sql` | Memperluas `catalog_items_kind_check` dengan `paper` | Warna kertas Sprint 3; tidak mengubah kolom, indeks, atau data. |
| `migrations/0003_feedback.sql` | Tabel `feedback_tickets` | Masukan anonim; tanpa kolom IP/User-Agent/cookie/token. |
| `migrations/0004_rooms.sql` | Tabel `rooms`, `room_members`, `room_frames`, `room_frame_idempotency` + constraint/indeks | Room online 2–4 orang; metadata state/pengaturan/tenggat/`seq`, token anggota sebagai hash SHA-256, metadata frame ternormalisasi, dan idempotensi unggah. Byte frame tidak disimpan di database. |
| `migrations/0005_catalog_s7.sql` | Memperluas `catalog_items_kind_check` dengan `flipbook_cover` dan `video_background` | Jenis katalog Flipbook S7; tidak mengubah kolom, indeks, atau data. |
| `seeds/0001_catalog_s5.sql` | Seed 36 item terbit | 12 desain strip, 4 kertas, 8 filter, 12 latar; idempoten untuk `(kind, slug)`. |
| `seeds/0002_catalog_s6_variant2.sql` | Seed varian strip `"2"` pada 4 desain | `klasik-kertas`, `film-perak`, `polaroid-mini`, `kolase-kisi`; memperbarui `spec` JSONB secara idempoten; `renderer.strip_spec` katalog tetap `2`. |
| `seeds/0003_catalog_s7.sql` | Seed 18 item S7 | 4 desain strip baru (`album-linen`, `jendela-pagi`, `malam-bintang`, `karnaval-kertas`) untuk total 16, 8 `flipbook_cover`, dan 6 `video_background`; total katalog terbit 54 item; idempoten untuk `(kind, slug)`. |

## Menerapkan migrasi dan seed

Jalankan berurutan pada database kosong dengan `ON_ERROR_STOP` agar kegagalan
langsung terlihat:

```sh
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0001_catalog.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0002_catalog_paper.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0003_feedback.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0004_rooms.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0005_catalog_s7.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/seeds/0001_catalog_s5.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/seeds/0002_catalog_s6_variant2.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/seeds/0003_catalog_s7.sql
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
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0004_rooms.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/migrations/0005_catalog_s7.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/seeds/0001_catalog_s5.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/seeds/0002_catalog_s6_variant2.sql
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f db/seeds/0003_catalog_s7.sql
go test ./...
psql "$DATABASE_URL" -c '\d+ catalog_items' -c '\d+ feedback_tickets' \
  -c '\d+ rooms' -c '\d+ room_members' -c '\d+ room_frames' \
  -c '\d+ room_frame_idempotency'
pg_ctl -D "$tmp/data" stop
rm -rf "$tmp"
```

`go test ./...` menjalankan uji integrasi PostgreSQL bila `DATABASE_URL`
diatur; tanpa variabel itu uji integrasi dilewati. Uji integrasi room
memerlukan seluruh migrasi `0001`–`0005` dan seed di atas; uji tersebut
menjalankan pembersihan database uji lewat fixture.

## Bentuk data

- `catalog_items.kind`: `strip_design`, `paper`, `filter`, `background`, `flipbook_cover`, atau `video_background`.
- `slug` unik per `kind`; hanya huruf kecil, angka, dan tanda hubung.
- `status`: `draft`, `published`, atau `archived`; endpoint katalog hanya
  mengirim `published`.
- `spec` wajib objek JSONB. Untuk `strip_design` mengikuti
  [spesifikasi template](../../docs/prd/template-spec.md) (varian `"3"`/`"4"`
  wajib, varian `"2"` opsional); untuk `paper`, `filter`, dan `background`
  mengikuti kontrak look Sprint 3.
- `is_new` dan `sort_order` dipakai katalog untuk penanda "Baru" dan urutan
  tampil.
- `feedback_tickets`: `id`, `category` (`saran`/`bug`/`lainnya`), `message`
  1–1000 karakter, `contact` dan `media_reference` opsional maks 200 karakter,
  `status` default `new`, `created_at`.
- `rooms`: `id` UUID, `state` (`waiting`/`capturing`/`result_available`/
  `closed`/`expired`), `capacity` 2–4, `invite_code` 8 karakter alfabet tanpa
  karakter ambigu (unik di antara room aktif), `policy_version`, pengaturan
  `design_id`/`paper_id`/`filter_id`/`background_id`/`countdown_seconds`
  (3/5/10), timestamp `created_at`, `expires_at`, `start_at`, `capture_at`,
  `capture_deadline`, `result_ready_at`, `media_delete_at`, `closed_at`,
  `close_reason`, dan `seq` event monoton. Tidak ada kolom IP, User-Agent,
  cookie, token plain, atau nama berkas kiriman.
- `room_members`: `id` UUID, `room_id`, `display_name` (2–24 karakter setelah
  trim/NFC), `role` (`host`/`participant`, satu host per room), `token_hash`
  unik (SHA-256), `consent_policy_version`, `consent_accepted_at`, `ready`,
  `joined_at`.
- `room_frames`: `id` UUID, `room_id`, `member_id` (unik per room), metadata
  `content_type` (`image/jpeg`), `width`/`height` 1–1600 (frame klien sudah
  dinormalisasi; unggahan 300–4096 divalidasi sebelum normalisasi),
  `size_bytes`, `uploaded_at`. Byte JPEG ada di
  `ROOM_MEDIA_DIR/rooms/<roomId>/<frameId>.jpg`, dihapus job retensi.
- `room_frame_idempotency`: `(room_id, member_id, key_hash)` kunci utama,
  `body_hash`, `response` (JSON respons awal untuk replay), `created_at`;
  ikut terhapus saat room dihapus (cascade).
