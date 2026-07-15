package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
	"time"

	"file-upload/internal/repository"
	"file-upload/internal/service"
	"file-upload/internal/storage"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// AnalysisTaskPayload defines the schema of the task message stored in Redis.
//
// This is the "contract" between the upload completion handler (producer)
// and the AI worker (consumer). Adding new fields here is backward-compatible
// as long as existing fields remain unchanged.
type AnalysisTaskPayload struct {
	SessionID string `json:"session_id"`
	FileID    string `json:"file_id"`
	FileName  string `json:"file_name"`
	ObjectKey string `json:"object_key"` // S3/MinIO key — may differ from FileName after upload
}

// AIWorker handles background processing of uploaded files using LLMs.
//
// Architecture: A fixed-size pool of goroutines share a single Redis connection
// and use BRPOP to atomically claim tasks. This prevents the same task from being
// processed by two workers simultaneously (Redis atomically pops one element per call).
type AIWorker struct {
	storage     storage.Storage
	aiService   service.AIService
	analysisRepo repository.AnalysisRepository
	rdb         *redis.Client
	queueName   string
	wg          sync.WaitGroup
	shutdown    chan struct{}
}

// NewAIWorker creates a background AI worker instance.
//
// Dependencies are injected via interfaces, making this testable —
// replace storage.Storage with a mock and service.AIService with MockAIService.
func NewAIWorker(
	stor storage.Storage,
	aiService service.AIService,
	analysisRepo repository.AnalysisRepository,
	rdb *redis.Client,
	queueName string,
) *AIWorker {
	return &AIWorker{
		storage:      stor,
		aiService:    aiService,
		analysisRepo: analysisRepo,
		rdb:          rdb,
		queueName:    queueName,
		shutdown:     make(chan struct{}),
	}
}

// Start spawns workerCount background Goroutines to process tasks concurrently.
//
// The ctx passed here controls the overall server lifetime —
// cancelling it (e.g. on SIGTERM) will cause all workers to drain and exit.
func (w *AIWorker) Start(ctx context.Context, workerCount int) {
	log.Printf("[AI Worker Pool] Starting %d workers on queue '%s'", workerCount, w.queueName)
	for i := 0; i < workerCount; i++ {
		w.wg.Add(1)
		go func(workerID int) {
			defer w.wg.Done()
			w.run(ctx, workerID)
		}(i)
	}
}

// Stop signals the worker pool to stop accepting new tasks and waits for
// all in-flight tasks to complete before returning. Safe for graceful shutdown.
func (w *AIWorker) Stop() {
	log.Println("[AI Worker Pool] Shutdown signal received, draining in-flight tasks...")
	close(w.shutdown)
	w.wg.Wait()
	log.Println("[AI Worker Pool] All workers stopped gracefully.")
}

// run is the main polling loop for a single worker goroutine.
//
// BRPOP blocks for up to blockTimeout seconds waiting for a task.
// This prevents busy-waiting and is more efficient than RPOP with a sleep loop.
func (w *AIWorker) run(ctx context.Context, workerID int) {
	const blockTimeout = 5 * time.Second
	log.Printf("[AI Worker %d] Started, listening on queue: %s", workerID, w.queueName)

	for {
		select {
		case <-w.shutdown:
			log.Printf("[AI Worker %d] Shutdown received, exiting loop.", workerID)
			return
		case <-ctx.Done():
			log.Printf("[AI Worker %d] Context cancelled, exiting loop.", workerID)
			return
		default:
			// BRPOP atomically removes and returns the last element of the list.
			// This gives us at-most-once delivery semantics per pop.
			res, err := w.rdb.BRPop(ctx, blockTimeout, w.queueName).Result()
			if err != nil {
				if errors.Is(err, redis.Nil) {
					// Normal: blockTimeout elapsed with no tasks — loop and check shutdown.
					continue
				}
				// Unexpected Redis error — log and back off to avoid log spam.
				log.Printf("[AI Worker %d] Redis BRPOP error: %v — backing off 2s", workerID, err)
				time.Sleep(2 * time.Second)
				continue
			}

			// BRPOP returns [queueName, messagePayload].
			if len(res) < 2 {
				continue
			}
			message := res[1]

			var payload AnalysisTaskPayload
			if err := json.Unmarshal([]byte(message), &payload); err != nil {
				log.Printf("[AI Worker %d] Malformed task payload — skipping: %v", workerID, err)
				continue
			}

			log.Printf("[AI Worker %d] Picked up task: SessionID=%s, File=%s", workerID, payload.SessionID, payload.FileName)

			if err := w.processTask(ctx, payload); err != nil {
				log.Printf("[AI Worker %d] Task FAILED: SessionID=%s — %v", workerID, payload.SessionID, err)
			} else {
				log.Printf("[AI Worker %d] Task COMPLETED: SessionID=%s", workerID, payload.SessionID)
			}
		}
	}
}

// processTask executes the full AI analysis pipeline for a single uploaded file.
//
// State machine transitions:
//   pending (task enqueued) → processing (worker picked up) → completed | failed
//
// The initial "processing" write acts as an optimistic lock:
// if two workers somehow race on the same task (shouldn't happen with BRPOP),
// the second write is idempotent thanks to ON CONFLICT DO UPDATE.
func (w *AIWorker) processTask(ctx context.Context, payload AnalysisTaskPayload) error {
	sessionID, err := uuid.Parse(payload.SessionID)
	if err != nil {
		return fmt.Errorf("invalid session_id UUID '%s': %w", payload.SessionID, err)
	}

	// Step 1: Mark the analysis as 'processing' in PostgreSQL.
	// This prevents re-processing if the worker crashes after downloading but before analysing.
	if err := w.upsertStatus(ctx, sessionID, repository.AIStatusProcessing, nil, nil); err != nil {
		return fmt.Errorf("failed to set status=processing: %w", err)
	}

	// Step 2: Download file content from MinIO/S3.
	// ObjectKey is the canonical S3 key (e.g. "uploads/2026/07/abc123.pdf").
	objectKey := payload.ObjectKey
	if objectKey == "" {
		// Fallback: use FileID as the key if ObjectKey wasn't set by the producer.
		objectKey = payload.FileID
	}

	fileContent, err := w.downloadFile(ctx, objectKey)
	if err != nil {
		w.recordFailure(ctx, sessionID, fmt.Errorf("download failed for key '%s': %w", objectKey, err))
		return err
	}

	// Step 3: Call the AI service for summarization and tagging.
	analysis, err := w.aiService.AnalyzeFile(ctx, fileContent, payload.FileName)
	if err != nil {
		w.recordFailure(ctx, sessionID, fmt.Errorf("LLM analysis failed: %w", err))
		return err
	}

	// Step 4: Persist the analysis result and flip state to 'completed'.
	if err := w.upsertStatus(ctx, sessionID, repository.AIStatusCompleted, analysis, nil); err != nil {
		return fmt.Errorf("failed to write completed analysis to DB: %w", err)
	}

	return nil
}

// downloadFile downloads file content from S3/MinIO via the Storage abstraction.
//
// We read the full body into memory here because the Gemini SDK expects []byte.
// For very large files (>10MB), consider using GeneratePresignedURL instead and
// passing the URL directly to a multimodal model that supports remote URLs.
func (w *AIWorker) downloadFile(ctx context.Context, objectKey string) ([]byte, error) {
	rc, err := w.storage.GetObject(ctx, objectKey)
	if err != nil {
		return nil, fmt.Errorf("GetObject failed: %w", err)
	}
	defer rc.Close() // Always close to release the underlying HTTP connection.

	content, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("failed to read object body: %w", err)
	}

	return content, nil
}

// upsertStatus is a helper that writes the current AI processing state to PostgreSQL.
// It constructs a FileAnalysis record and delegates to the AnalysisRepository.
func (w *AIWorker) upsertStatus(ctx context.Context, sessionID uuid.UUID, status repository.AIStatus, result *service.AnalysisResult, taskErr error) error {
	record := &repository.FileAnalysis{
		SessionID: sessionID,
		Status:    status,
	}

	if result != nil {
		record.Summary = &result.Summary
		record.Tags = result.Tags
	}

	if taskErr != nil {
		errStr := taskErr.Error()
		record.ErrorMessage = &errStr
	}

	return w.analysisRepo.UpsertAnalysis(ctx, record)
}

// recordFailure is a convenience wrapper that marks an analysis as 'failed' in the DB.
// Errors from the DB write itself are only logged — we don't want a secondary failure
// to mask the root cause error propagated back to the caller.
func (w *AIWorker) recordFailure(ctx context.Context, sessionID uuid.UUID, taskErr error) {
	if err := w.upsertStatus(ctx, sessionID, repository.AIStatusFailed, nil, taskErr); err != nil {
		log.Printf("[AI Worker] WARNING: failed to persist error state for SessionID=%s: %v", sessionID, err)
	}
}
