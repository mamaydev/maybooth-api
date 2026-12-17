-- 0005_catalog_s7.sql
-- Sprint 7 menambahkan jenis katalog `flipbook_cover` dan `video_background`
-- untuk flipbook. Tidak ada endpoint baru; katalog tetap GET /api/v1/catalog.

ALTER TABLE catalog_items
    DROP CONSTRAINT catalog_items_kind_check;

ALTER TABLE catalog_items
    ADD CONSTRAINT catalog_items_kind_check
        CHECK (kind IN ('strip_design', 'filter', 'background', 'paper', 'flipbook_cover', 'video_background'));

COMMENT ON TABLE catalog_items IS
    'Item katalog Maybooth (desain strip, filter, latar studio, warna kertas, sampul flipbook, latar video flipbook).';
