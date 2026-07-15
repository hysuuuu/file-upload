package repository

import (
	"context"

	"github.com/google/uuid"
)

// AnalysisRepository defines the data access methods for the file_analyses table.
// Kept deliberately separate from UploadRepository for Single Responsibility.
type AnalysisRepository interface {
	// UpsertAnalysis inserts a new analysis record or updates an existing one
	// identified by session_id. Using UPSERT gives us idempotent writes —
	// safe to call multiple times on worker retries without duplicating rows.
	UpsertAnalysis(ctx context.Context, analysis *FileAnalysis) error

	// GetAnalysisBySessionID fetches the AI result for a given upload session.
	// Returns nil (with no error) when no record exists yet.
	GetAnalysisBySessionID(ctx context.Context, sessionID uuid.UUID) (*FileAnalysis, error)
}
