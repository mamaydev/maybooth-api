-- 0002_catalog_paper.sql
-- Sprint 3 menambahkan jenis katalog `paper` (warna kertas). Tidak ada endpoint
-- baru; endpoint katalog dan aturan terbit tetap scope Sprint 5.

ALTER TABLE catalog_items
    DROP CONSTRAINT catalog_items_kind_check;

ALTER TABLE catalog_items
    ADD CONSTRAINT catalog_items_kind_check
        CHECK (kind IN ('strip_design', 'filter', 'background', 'paper'));

COMMENT ON TABLE catalog_items IS
    'Item katalog Maybooth (desain strip, filter, latar, warna kertas). Spec mengikuti kontrak template.';
