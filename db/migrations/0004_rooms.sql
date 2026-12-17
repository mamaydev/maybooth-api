-- 0004_rooms.sql
-- Sprint 6: room online 2–4 orang. Metadata persisten di PostgreSQL; byte
-- frame sementara disimpan di ROOM_MEDIA_DIR dan tidak dicatat di sini.
-- Tidak ada kolom IP, User-Agent, cookie, token plain, atau nama berkas kiriman.

CREATE TABLE rooms (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    state text NOT NULL DEFAULT 'waiting',
    capacity integer NOT NULL,
    invite_code text NOT NULL,
    policy_version text NOT NULL,
    design_id text NOT NULL,
    paper_id text NOT NULL,
    filter_id text NOT NULL,
    background_id text,
    countdown_seconds integer NOT NULL DEFAULT 5,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    start_at timestamptz,
    capture_at timestamptz,
    capture_deadline timestamptz,
    result_ready_at timestamptz,
    media_delete_at timestamptz,
    closed_at timestamptz,
    close_reason text,
    seq bigint NOT NULL DEFAULT 0,
    CONSTRAINT rooms_state_check
        CHECK (state IN ('waiting', 'capturing', 'result_available', 'closed', 'expired')),
    CONSTRAINT rooms_capacity_check
        CHECK (capacity BETWEEN 2 AND 4),
    CONSTRAINT rooms_countdown_check
        CHECK (countdown_seconds IN (3, 5, 10)),
    CONSTRAINT rooms_invite_code_check
        CHECK (invite_code ~ '^[ABCDEFGHJKLMNPQRSTUVWXYZ23456789]{8}$'),
    CONSTRAINT rooms_close_reason_check
        CHECK (close_reason IS NULL OR close_reason IN ('host_closed', 'capture_incomplete', 'waiting_expired', 'retention_elapsed')),
    CONSTRAINT rooms_seq_check
        CHECK (seq >= 0)
);

-- Kode undangan hanya perlu unik di antara room aktif.
CREATE UNIQUE INDEX rooms_active_invite_code_idx
    ON rooms (invite_code)
    WHERE state IN ('waiting', 'capturing', 'result_available');

CREATE INDEX rooms_cleanup_idx
    ON rooms (state, expires_at, capture_deadline, media_delete_at);

CREATE TABLE room_members (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id uuid NOT NULL REFERENCES rooms (id) ON DELETE CASCADE,
    display_name text NOT NULL,
    role text NOT NULL,
    token_hash text NOT NULL,
    consent_policy_version text NOT NULL,
    consent_accepted_at timestamptz NOT NULL,
    ready boolean NOT NULL DEFAULT false,
    joined_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT room_members_role_check
        CHECK (role IN ('host', 'participant')),
    CONSTRAINT room_members_display_name_check
        CHECK (char_length(display_name) BETWEEN 2 AND 24),
    CONSTRAINT room_members_token_hash_key UNIQUE (token_hash)
);

CREATE UNIQUE INDEX room_members_one_host_idx
    ON room_members (room_id)
    WHERE role = 'host';

CREATE INDEX room_members_room_idx
    ON room_members (room_id, joined_at, id);

CREATE TABLE room_frames (
    id uuid PRIMARY KEY,
    room_id uuid NOT NULL REFERENCES rooms (id) ON DELETE CASCADE,
    member_id uuid NOT NULL REFERENCES room_members (id) ON DELETE CASCADE,
    content_type text NOT NULL DEFAULT 'image/jpeg',
    width integer NOT NULL,
    height integer NOT NULL,
    size_bytes integer NOT NULL,
    uploaded_at timestamptz NOT NULL,
    CONSTRAINT room_frames_content_type_check
        CHECK (content_type = 'image/jpeg'),
    CONSTRAINT room_frames_dimensions_check
        CHECK (width BETWEEN 1 AND 1600 AND height BETWEEN 1 AND 1600),
    CONSTRAINT room_frames_size_check
        CHECK (size_bytes > 0),
    CONSTRAINT room_frames_room_member_key
        UNIQUE (room_id, member_id)
);

CREATE INDEX room_frames_room_idx
    ON room_frames (room_id, uploaded_at, id);

CREATE TABLE room_frame_idempotency (
    room_id uuid NOT NULL REFERENCES rooms (id) ON DELETE CASCADE,
    member_id uuid NOT NULL REFERENCES room_members (id) ON DELETE CASCADE,
    key_hash text NOT NULL,
    body_hash text NOT NULL,
    response text NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (room_id, member_id, key_hash)
);

COMMENT ON TABLE rooms IS
    'Room online 2–4 orang; state, pengaturan, tenggat, dan seq event.';
COMMENT ON TABLE room_members IS
    'Anggota room; token disimpan sebagai hash SHA-256 dan consent per anggota.';
COMMENT ON TABLE room_frames IS
    'Metadata satu frame ternormalisasi per anggota; byte di ROOM_MEDIA_DIR.';
COMMENT ON TABLE room_frame_idempotency IS
    'Kunci idempotensi unggah frame per anggota dan respons awal untuk replay.';
