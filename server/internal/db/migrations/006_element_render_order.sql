ALTER TABLE elements
    ADD COLUMN IF NOT EXISTS render_order bigint NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS elements_page_render_order_idx
    ON elements (book_id, page_idx, render_order, elem_id) WHERE NOT deleted;
