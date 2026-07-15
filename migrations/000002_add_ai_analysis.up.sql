-- Create ENUM type for AI processing status
CREATE TYPE ai_status AS ENUM ('pending', 'processing', 'completed', 'failed');

-- file_analyses: Stores the output of the AI summarization and tag generation.
-- It references upload_sessions via a foreign key with ON DELETE CASCADE.
CREATE TABLE IF NOT EXISTS file_analyses (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id UUID NOT NULL REFERENCES upload_sessions(id) ON DELETE CASCADE,
    summary TEXT,
    tags TEXT[], -- Storing tags as a PostgreSQL text array
    status ai_status NOT NULL DEFAULT 'pending',
    error_message TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT unique_session_analysis UNIQUE (session_id)
);

-- Index on session_id for fast lookups
CREATE INDEX IF NOT EXISTS idx_file_analyses_session_id ON file_analyses(session_id);

-- Trigger to maintain 'updated_at' for file_analyses
CREATE TRIGGER update_file_analyses_updated_at 
BEFORE UPDATE ON file_analyses 
FOR EACH ROW 
EXECUTE PROCEDURE update_updated_at_column();
