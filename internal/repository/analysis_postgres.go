package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

type postgresAnalysisRepository struct {
	db *sqlx.DB
}

// NewPostgresAnalysisRepository creates the Postgres implementation of AnalysisRepository.
func NewPostgresAnalysisRepository(db *sqlx.DB) AnalysisRepository {
	return &postgresAnalysisRepository{db: db}
}

// UpsertAnalysis writes or updates an analysis record.
//
// Design note: ON CONFLICT (session_id) DO UPDATE ensures idempotency.
// If the worker crashes mid-flight and retries, this won't create duplicate rows.
// We selectively update only the fields that can change across lifecycle transitions
// (summary, tags, status, error_message, updated_at).
func (r *postgresAnalysisRepository) UpsertAnalysis(ctx context.Context, analysis *FileAnalysis) error {
	query := `
		INSERT INTO file_analyses (session_id, summary, tags, status, error_message)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (session_id) DO UPDATE
		SET
			summary       = EXCLUDED.summary,
			tags          = EXCLUDED.tags,
			status        = EXCLUDED.status,
			error_message = EXCLUDED.error_message,
			updated_at    = NOW()
		RETURNING id, created_at, updated_at`

	// pq.Array() is required to correctly serialize []string into PostgreSQL's text[] format.
	err := r.db.QueryRowContext(ctx, query,
		analysis.SessionID,
		analysis.Summary,
		pq.Array(analysis.Tags),
		analysis.Status,
		analysis.ErrorMessage,
	).Scan(&analysis.ID, &analysis.CreatedAt, &analysis.UpdatedAt)

	return err
}

// GetAnalysisBySessionID retrieves the analysis record for a session.
//
// Returns nil, nil (not an error) when no record is found yet,
// so callers can distinguish "not started" from a real DB failure.
func (r *postgresAnalysisRepository) GetAnalysisBySessionID(ctx context.Context, sessionID uuid.UUID) (*FileAnalysis, error) {
	var analysis FileAnalysis

	query := `SELECT id, session_id, summary, tags, status, error_message, created_at, updated_at
	          FROM file_analyses WHERE session_id = $1`

	// Must use pq.Array() on the destination side too, to scan PostgreSQL text[] into []string.
	err := r.db.QueryRowContext(ctx, query, sessionID).Scan(
		&analysis.ID,
		&analysis.SessionID,
		&analysis.Summary,
		pq.Array(&analysis.Tags),
		&analysis.Status,
		&analysis.ErrorMessage,
		&analysis.CreatedAt,
		&analysis.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Not yet created — return nil without error to allow callers to handle gracefully.
			return nil, nil
		}
		return nil, err
	}

	return &analysis, nil
}
