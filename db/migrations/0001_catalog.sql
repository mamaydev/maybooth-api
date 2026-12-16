-- 0001_catalog.sql
-- Skema katalog Sprint 2. Tidak ada endpoint pada sprint ini; endpoint katalog
-- dan aturan terbit tetap scope Sprint 5.

CREATE TABLE catalog_items (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    kind text NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    status text NOT NULL DEFAULT 'draft',
    is_new boolean NOT NULL DEFAULT false,
    sort_order integer NOT NULL DEFAULT 0,
    spec jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT catalog_items_kind_check
        CHECK (kind IN ('strip_design', 'filter', 'background')),
    CONSTRAINT catalog_items_slug_check
        CHECK (slug ~ '^[a-z0-9-]+$'),
    CONSTRAINT catalog_items_name_check
        CHECK (char_length(name) BETWEEN 1 AND 60),
    CONSTRAINT catalog_items_status_check
        CHECK (status IN ('draft', 'published', 'archived')),
    CONSTRAINT catalog_items_sort_order_check
        CHECK (sort_order >= 0),
    CONSTRAINT catalog_items_spec_object_check
        CHECK (jsonb_typeof(spec) = 'object'),
    CONSTRAINT catalog_items_kind_slug_key UNIQUE (kind, slug)
);

-- Daftar terbit diurutkan untuk katalog publik. Varian desain (3/4 foto) tetap
-- berada di dalam spec JSONB agar kontrak renderer tidak terpecah ke kolom.
CREATE INDEX catalog_items_published_idx
    ON catalog_items (kind, sort_order, slug)
    WHERE status = 'published';

COMMENT ON TABLE catalog_items IS
    'Item katalog Maybooth (desain strip, filter, latar). Spec mengikuti kontrak template.';
COMMENT ON COLUMN catalog_items.spec IS
    'Spec JSONB sesuai jenis item; untuk strip_design memakai spec v2.';
