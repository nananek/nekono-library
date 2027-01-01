ALTER TABLE uploads DROP CONSTRAINT IF EXISTS uploads_state_check;
ALTER TABLE uploads ADD CONSTRAINT uploads_state_check
    CHECK (state IN ('open', 'finalizing', 'completing', 'completed', 'importing', 'aborted', 'expired'));

ALTER TABLE uploads ADD COLUMN IF NOT EXISTS completed_at timestamptz;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS importing_at timestamptz;

UPDATE uploads SET completed_at = now()
WHERE state IN ('completed', 'importing') AND completed_at IS NULL;

CREATE INDEX IF NOT EXISTS uploads_completed_at_idx
    ON uploads (completed_at) WHERE state IN ('completed', 'importing');

CREATE INDEX IF NOT EXISTS uploads_importing_at_idx
    ON uploads (importing_at) WHERE state = 'importing';
