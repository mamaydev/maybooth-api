-- 0003_feedback.sql
-- Sprint 5 menambahkan tabel masukan anonim. Tidak menyimpan IP, User-Agent,
-- cookie, atau token.

CREATE TABLE feedback_tickets (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    category text NOT NULL,
    message text NOT NULL,
    contact text,
    media_reference text,
    status text NOT NULL DEFAULT 'new',
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT feedback_tickets_category_check
        CHECK (category IN ('saran', 'bug', 'lainnya')),
    CONSTRAINT feedback_tickets_message_check
        CHECK (char_length(message) BETWEEN 1 AND 1000),
    CONSTRAINT feedback_tickets_contact_check
        CHECK (contact IS NULL OR char_length(contact) BETWEEN 1 AND 200),
    CONSTRAINT feedback_tickets_media_reference_check
        CHECK (media_reference IS NULL OR char_length(media_reference) BETWEEN 1 AND 200),
    CONSTRAINT feedback_tickets_status_check
        CHECK (status IN ('new'))
);

CREATE INDEX feedback_tickets_created_at_idx
    ON feedback_tickets (created_at DESC);

COMMENT ON TABLE feedback_tickets IS
    'Masukan pengguna tanpa akun dari endpoint publik; tanpa metadata jaringan.';
