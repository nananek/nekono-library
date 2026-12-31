CREATE TABLE IF NOT EXISTS assets (
    object_key text PRIMARY KEY,
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'deleting')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS assets_state_idx ON assets (state);

INSERT INTO assets(object_key)
SELECT DISTINCT key FROM (
    SELECT bg_ref->>'object_key' AS key FROM pages WHERE COALESCE(bg_ref->>'object_key', '') <> ''
    UNION
    SELECT cover_path AS key FROM books WHERE cover_path <> ''
    UNION
    SELECT 'assets/' || lower(data->>'attachment') AS key FROM elements
        WHERE NOT deleted AND data->>'attachment' IS NOT NULL AND data->>'attachment' <> ''
) referenced WHERE key <> ''
ON CONFLICT (object_key) DO NOTHING;

CREATE TABLE IF NOT EXISTS book_assets (
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    object_key text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (book_id, object_key)
);

CREATE INDEX IF NOT EXISTS book_assets_object_key_idx ON book_assets (object_key);
