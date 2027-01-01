CREATE INDEX IF NOT EXISTS auth_challenges_expires_at_idx ON auth_challenges (expires_at);
CREATE INDEX IF NOT EXISTS sessions_expires_at_idx ON sessions (expires_at);
