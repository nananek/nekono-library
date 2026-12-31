CREATE TABLE IF NOT EXISTS book_assets (
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    object_key text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (book_id, object_key)
);

CREATE INDEX IF NOT EXISTS book_assets_object_key_idx ON book_assets (object_key);
