package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"path/filepath"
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
// Following ADR-0005 (Thin Payload), we only pass the unique file_id.
// The worker will fetch the absolute latest state (file_name, object_key)
// from the PostgreSQL database to prevent race conditions.
type AnalysisTaskPayload struct {
	FileID string `json:"file_id"`
}

// AIWorker handles background processing of uploaded files using LLMs.
type AIWorker struct {
	storage      storage.Storage
	aiService    service.AIService
	analysisRepo repository.AnalysisRepository
	uploadRepo   repository.UploadRepository // Added to support Thin Payload lookup
	rdb          *redis.Client
	queueName    string
	wg           sync.WaitGroup
}

// NewAIWorker creates a background AI worker instance.
func NewAIWorker(
	stor storage.Storage,
	aiService service.AIService,
	analysisRepo repository.AnalysisRepository,
	uploadRepo repository.UploadRepository,
	rdb *redis.Client,
	queueName string,
) *AIWorker {
	return &AIWorker{
		storage:      stor,
		aiService:    aiService,
		analysisRepo: analysisRepo,
		uploadRepo:   uploadRepo,
		rdb:          rdb,
		queueName:    queueName,
	}
}

// Start spawns workerCount background Goroutines to process tasks concurrently.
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
// all in-flight tasks to complete before returning.
func (w *AIWorker) Stop() {
	log.Println("[AI Worker Pool] Shutdown signal received, draining in-flight tasks...")
	w.wg.Wait()
	log.Println("[AI Worker Pool] All workers stopped gracefully.")
}

// run is the main polling loop for a single worker goroutine.
func (w *AIWorker) run(ctx context.Context, workerID int) {
	const blockTimeout = 5 * time.Second
	log.Printf("[AI Worker %d] Started, listening on queue: %s", workerID, w.queueName)

	for {
		select {
		case <-ctx.Done():
			log.Printf("[AI Worker %d] Context cancelled, exiting loop.", workerID)
			return
		default:
			// BRPOP atomically removes and returns the last element of the list.
			res, err := w.rdb.BRPop(ctx, blockTimeout, w.queueName).Result()
			if err != nil {
				if errors.Is(err, redis.Nil) {
					continue
				}
				log.Printf("[AI Worker %d] Redis BRPOP error: %v — backing off 2s", workerID, err)
				time.Sleep(2 * time.Second)
				continue
			}

			if len(res) < 2 {
				continue
			}
			message := res[1]

			var payload AnalysisTaskPayload
			if err := json.Unmarshal([]byte(message), &payload); err != nil {
				log.Printf("[AI Worker %d] Malformed task payload — skipping: %v", workerID, err)
				continue
			}

			log.Printf("[AI Worker %d] Picked up task: FileID=%s", workerID, payload.FileID)

			if err := w.processTask(ctx, payload); err != nil {
				log.Printf("[AI Worker %d] Task FAILED: FileID=%s — %v", workerID, payload.FileID, err)
			} else {
				log.Printf("[AI Worker %d] Task COMPLETED: FileID=%s", workerID, payload.FileID)
			}
		}
	}
}

// processTask executes the full AI analysis pipeline for a single uploaded file.
func (w *AIWorker) processTask(ctx context.Context, payload AnalysisTaskPayload) error {
	// Step 1: Fetch latest Session from PostgreSQL (Thin Payload hydration)
	sessionID, err := uuid.Parse(payload.FileID)
	if err != nil {
		return fmt.Errorf("invalid file_id uuid '%s': %w", payload.FileID, err)
	}

	session, err := w.uploadRepo.GetSessionByID(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("failed to fetch session for file_id '%s': %w", payload.FileID, err)
	}

	// Step 2: Mark the analysis as 'processing'
	if err := w.upsertStatus(ctx, sessionID, repository.AIStatusProcessing, nil, nil); err != nil {
		return fmt.Errorf("failed to set status=processing: %w", err)
	}

	// Step 3: Download file content from MinIO/S3.
	// ObjectKey is derived exactly how the upload handler does it.
	objectKey := session.ID.String() + filepath.Ext(session.FileName)

	fileContent, err := w.downloadFile(ctx, objectKey)
	if err != nil {
		w.recordFailure(ctx, sessionID, fmt.Errorf("download failed for key '%s': %w", objectKey, err))
		return err
	}

	// Step 4: Call the AI service for summarization and tagging.
	analysis, err := w.aiService.AnalyzeFile(ctx, fileContent, session.FileName)
	if err != nil {
		w.recordFailure(ctx, sessionID, fmt.Errorf("LLM analysis failed: %w", err))
		return err
	}

	// Step 5: Persist the analysis result and flip state to 'completed'.
	if err := w.upsertStatus(ctx, sessionID, repository.AIStatusCompleted, analysis, nil); err != nil {
		return fmt.Errorf("failed to write completed analysis to DB: %w", err)
	}

	return nil
}

func (w *AIWorker) downloadFile(ctx context.Context, objectKey string) ([]byte, error) {
	rc, err := w.storage.GetObject(ctx, objectKey)
	if err != nil {
		return nil, fmt.Errorf("GetObject failed: %w", err)
	}
	defer rc.Close()

	content, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("failed to read object body: %w", err)
	}

	return content, nil
}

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

func (w *AIWorker) recordFailure(ctx context.Context, sessionID uuid.UUID, taskErr error) {
	if err := w.upsertStatus(ctx, sessionID, repository.AIStatusFailed, nil, taskErr); err != nil {
		log.Printf("[AI Worker] WARNING: failed to persist error state for SessionID=%s: %v", sessionID, err)
	}
}
