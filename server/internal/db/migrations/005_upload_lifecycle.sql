ALTER TABLE uploads DROP CONSTRAINT IF EXISTS uploads_state_check;
ALTER TABLE uploads ADD CONSTRAINT uploads_state_check
    CHECK (state IN ('open', 'finalizing', 'completing', 'completed', 'aborted', 'expired'));

ALTER TABLE uploads ADD COLUMN IF NOT EXISTS mode text NOT NULL DEFAULT 'multipart';
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS version bigint NOT NULL DEFAULT 0;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS base_size bigint NOT NULL DEFAULT 0;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS final_sha256 text NOT NULL DEFAULT '';

UPDATE uploads SET mode='legacy_staged' WHERE multipart_id='staged';

CREATE TABLE IF NOT EXISTS upload_reclaim_queue (
    object_key text PRIMARY KEY,
    upload_id uuid NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'active', 'reclaim')),
    multipart_id text NOT NULL DEFAULT '',
    enqueued_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS upload_reclaim_queue_upload_idx
    ON upload_reclaim_queue (upload_id, state);

CREATE INDEX IF NOT EXISTS upload_reclaim_queue_state_idx
    ON upload_reclaim_queue (state, updated_at);
