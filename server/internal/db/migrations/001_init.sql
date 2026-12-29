CREATE EXTENSION IF NOT EXISTS pgroonga;

CREATE TABLE IF NOT EXISTS folders (
    id uuid PRIMARY KEY,
    parent_id uuid REFERENCES folders(id) ON DELETE RESTRICT,
    name text NOT NULL,
    sort_key text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS folders_parent_name_key
    ON folders (COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), name);

CREATE TABLE IF NOT EXISTS books (
    id uuid PRIMARY KEY,
    title text NOT NULL,
    author text NOT NULL DEFAULT '',
    folder_id uuid REFERENCES folders(id) ON DELETE SET NULL,
    source_kind text NOT NULL CHECK (source_kind IN ('pdf', 'goodnotes', 'images')),
    sha256 text NOT NULL,
    page_count integer NOT NULL DEFAULT 0,
    cover_path text NOT NULL DEFAULT '',
    lang text NOT NULL DEFAULT '',
    meta jsonb NOT NULL DEFAULT '{}'::jsonb,
    deleted_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS books_sha256_active_key
    ON books (sha256) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS books_folder_id_idx ON books (folder_id) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS tags (
    id uuid PRIMARY KEY,
    name text NOT NULL UNIQUE
);

CREATE TABLE IF NOT EXISTS book_tags (
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    tag_id uuid NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
    PRIMARY KEY (book_id, tag_id)
);

CREATE TABLE IF NOT EXISTS pages (
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    idx integer NOT NULL,
    width_pt double precision NOT NULL,
    height_pt double precision NOT NULL,
    bg_ref jsonb NOT NULL DEFAULT '{}'::jsonb,
    text text NOT NULL DEFAULT '',
    search_text text NOT NULL DEFAULT '',
    text_source text NOT NULL DEFAULT 'pdf',
    text_revision integer NOT NULL DEFAULT 1,
    words jsonb NOT NULL DEFAULT '[]'::jsonb,
    PRIMARY KEY (book_id, idx)
);

CREATE INDEX IF NOT EXISTS pages_search_text_pgroonga
    ON pages USING pgroonga (search_text)
    WITH (tokenizer = 'TokenBigram', normalizer = 'NormalizerAuto');

CREATE TABLE IF NOT EXISTS page_text_revisions (
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    page_idx integer NOT NULL,
    revision integer NOT NULL,
    text text NOT NULL DEFAULT '',
    search_text text NOT NULL DEFAULT '',
    words jsonb NOT NULL DEFAULT '[]'::jsonb,
    source text NOT NULL DEFAULT 'pdf',
    created_by text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (book_id, page_idx, revision)
);

CREATE TABLE IF NOT EXISTS elements (
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    page_idx integer NOT NULL,
    elem_id uuid NOT NULL,
    kind text NOT NULL,
    data jsonb NOT NULL DEFAULT '{}'::jsonb,
    lww_counter bigint NOT NULL DEFAULT 0,
    lww_hash text NOT NULL DEFAULT '',
    deleted boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (book_id, page_idx, elem_id)
);

CREATE TABLE IF NOT EXISTS ops (
    cursor bigserial PRIMARY KEY,
    op_id uuid NOT NULL UNIQUE,
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    page_idx integer NOT NULL,
    elem_id uuid NOT NULL,
    kind text NOT NULL,
    payload jsonb NOT NULL DEFAULT '{}'::jsonb,
    counter bigint NOT NULL DEFAULT 0,
    hash text NOT NULL DEFAULT '',
    device_id text NOT NULL DEFAULT '',
    ts timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ops_book_cursor_idx ON ops (book_id, cursor);

CREATE TABLE IF NOT EXISTS outlines (
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    node_id uuid NOT NULL,
    parent_id uuid,
    title text NOT NULL,
    page_idx integer NOT NULL,
    sort_key text NOT NULL DEFAULT '',
    PRIMARY KEY (book_id, node_id)
);

CREATE TABLE IF NOT EXISTS jobs (
    id uuid PRIMARY KEY,
    kind text NOT NULL,
    args jsonb NOT NULL DEFAULT '{}'::jsonb,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'done', 'failed')),
    progress integer NOT NULL DEFAULT 0,
    error text NOT NULL DEFAULT '',
    result jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz
);
CREATE INDEX IF NOT EXISTS jobs_state_created_idx ON jobs (state, created_at);

CREATE TABLE IF NOT EXISTS uploads (
    id uuid PRIMARY KEY,
    state text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'completed', 'aborted', 'expired')),
    filename text NOT NULL,
    size bigint NOT NULL,
    sha256 text NOT NULL DEFAULT '',
    received bigint NOT NULL DEFAULT 0,
    object_key text NOT NULL,
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    job_id uuid,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    chunk_size bigint NOT NULL DEFAULT 16777216,
    multipart_id text NOT NULL DEFAULT '',
    parts jsonb NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE IF NOT EXISTS devices (
    id text PRIMARY KEY,
    name text NOT NULL DEFAULT '',
    last_seen timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS users (
    id uuid PRIMARY KEY,
    display_name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS passkeys (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    credential_id bytea NOT NULL UNIQUE,
    public_key bytea NOT NULL,
    sign_count bigint NOT NULL DEFAULT 0,
    transports text NOT NULL DEFAULT '',
    aaguid bytea NOT NULL DEFAULT ''::bytea,
    backup_eligible boolean NOT NULL DEFAULT false,
    backup_state boolean NOT NULL DEFAULT false,
    label text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);

CREATE TABLE IF NOT EXISTS auth_challenges (
    id uuid PRIMARY KEY,
    kind text NOT NULL,
    challenge bytea NOT NULL,
    user_id uuid,
    expires_at timestamptz NOT NULL,
    used_at timestamptz
);

CREATE TABLE IF NOT EXISTS sessions (
    id uuid PRIMARY KEY,
    token_hash bytea NOT NULL UNIQUE,
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    user_agent text NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS agent_tokens (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    scopes jsonb NOT NULL DEFAULT '[]'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at timestamptz
);

CREATE TABLE IF NOT EXISTS approvals (
    id uuid PRIMARY KEY,
    tool text NOT NULL,
    scope_type text NOT NULL,
    scope_id text NOT NULL,
    args jsonb NOT NULL DEFAULT '{}'::jsonb,
    args_hash text NOT NULL,
    summary jsonb NOT NULL DEFAULT '{}'::jsonb,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'approved', 'denied', 'expired', 'executed', 'failed')),
    requested_by text NOT NULL DEFAULT '',
    decided_at timestamptz,
    decided_by text NOT NULL DEFAULT '',
    expires_at timestamptz NOT NULL,
    result jsonb NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE IF NOT EXISTS audit_log (
    id uuid PRIMARY KEY,
    actor_type text NOT NULL,
    actor text NOT NULL,
    action text NOT NULL,
    target text NOT NULL,
    detail jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now()
);
