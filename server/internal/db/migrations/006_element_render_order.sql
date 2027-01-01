ALTER TABLE elements
    ADD COLUMN IF NOT EXISTS render_order bigint NOT NULL DEFAULT 0;

WITH ordered AS (
    SELECT ctid,
           book_id,
           page_idx,
           ROW_NUMBER() OVER (
               PARTITION BY book_id, page_idx
               ORDER BY updated_at ASC, elem_id ASC
           ) AS rn
    FROM elements
    WHERE render_order = 0
),
page_max AS (
    SELECT book_id, page_idx, COALESCE(MAX(render_order), 0) AS max_order
    FROM elements
    GROUP BY book_id, page_idx
)
UPDATE elements e
SET render_order = m.max_order + o.rn
FROM ordered o
JOIN page_max m ON m.book_id = o.book_id AND m.page_idx = o.page_idx
WHERE e.ctid = o.ctid;

CREATE INDEX IF NOT EXISTS elements_page_render_order_idx
    ON elements (book_id, page_idx, render_order, elem_id) WHERE NOT deleted;
