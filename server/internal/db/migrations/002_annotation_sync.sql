ALTER TABLE elements
    ADD COLUMN IF NOT EXISTS lww_device_id text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS ops_book_cursor_idx ON ops (book_id, cursor);
CREATE INDEX IF NOT EXISTS ops_device_ts_idx ON ops (device_id, ts DESC);
CREATE INDEX IF NOT EXISTS elements_live_page_idx ON elements (book_id, page_idx) WHERE NOT deleted;
