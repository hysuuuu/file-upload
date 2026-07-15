package repository

import (
	"time"

	"github.com/google/uuid"
)

// AIStatus represents the state machine for the AI analysis lifecycle.
// Maps to the 'ai_status' ENUM type in PostgreSQL.
type AIStatus string

const (
	AIStatusPending    AIStatus = "pending"
	AIStatusProcessing AIStatus = "processing"
	AIStatusCompleted  AIStatus = "completed"
	AIStatusFailed     AIStatus = "failed"
)

// FileAnalysis represents a row in the 'file_analyses' table.
// It captures the full result of an AI summarization job.
type FileAnalysis struct {
	ID           uuid.UUID  `db:"id"`
	SessionID    uuid.UUID  `db:"session_id"`
	Summary      *string    `db:"summary"`       // Nullable until AI completes
	Tags         []string   `db:"tags"`          // PostgreSQL text[] — use pq.Array() when scanning
	Status       AIStatus   `db:"status"`
	ErrorMessage *string    `db:"error_message"` // Populated on failure
	CreatedAt    time.Time  `db:"created_at"`
	UpdatedAt    time.Time  `db:"updated_at"`
}
