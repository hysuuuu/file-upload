-- Drop trigger first
DROP TRIGGER IF EXISTS update_file_analyses_updated_at ON file_analyses;

-- Drop index
DROP INDEX IF EXISTS idx_file_analyses_session_id;

-- Drop table
DROP TABLE IF EXISTS file_analyses;

-- Drop ENUM type
DROP TYPE IF EXISTS ai_status;
