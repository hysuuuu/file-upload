package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"

	"file-upload/internal/repository"
	"file-upload/internal/storage"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// UploadHandler holds the dependencies needed for the upload API.
type UploadHandler struct {
	repo    repository.UploadRepository
	storage storage.Storage
	rdb     *redis.Client
}

// NewUploadHandler creates a new handler instance.
func NewUploadHandler(repo repository.UploadRepository, stor storage.Storage, rdb *redis.Client) *UploadHandler {
	return &UploadHandler{
		repo:    repo,
		storage: stor,
		rdb:     rdb,
	}
}

type InitiateRequest struct {
	FileName string `json:"file_name"`
	FileSize int64  `json:"file_size"`
}

// HandleInitiate starts a new multipart upload session.
// Method: POST /upload/initiate
func (h *UploadHandler) HandleInitiate(w http.ResponseWriter, r *http.Request) {
	var req InitiateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// generate a unique ID for tracking and as the S3 object key to avoid collisions
	sessionID := uuid.New()
	objectKey := sessionID.String() + filepath.Ext(req.FileName)

	uploadID, err := h.storage.InitiateMultipartUpload(r.Context(), objectKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	session := &repository.UploadSession{
		ID:         sessionID,
		FileName:   req.FileName,
		FileSize:   req.FileSize,
		Status:     repository.StatusPending,
		S3UploadID: uploadID,
	}

	if err := h.repo.CreateSession(r.Context(), session); err != nil {
		// ponytail: skipping S3 cleanup on DB failure. The GC Cron will abort abandoned S3 uploads later. YAGNI.
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"session_id": session.ID,
		"upload_id":  session.S3UploadID, // give to client if they need to send parts
	})
}

// HandleUploadPart receives a single chunk of the file.
// Method: PUT /upload/{uploadId}/part/{partNumber}
func (h *UploadHandler) HandleUploadPart(w http.ResponseWriter, r *http.Request) {
	// 1. Extract {uploadId} and {partNumber} from URL path.
	// 2. Verify checksum (Data Integrity Validation) if provided in headers.
	// 3. Call h.storage.UploadPart using r.Body.
	// 4. Save the returned ETag and part status to DB via h.repo.UpsertChunkState.
	// 5. Return success JSON.

	sessionID, err := uuid.Parse(r.PathValue("uploadId"))
	if err != nil {
		http.Error(w, "invalid session ID", http.StatusBadRequest)
		return
	}

	session, err := h.repo.GetSessionByID(r.Context(), sessionID)
	if err != nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	partNum, err := strconv.Atoi(r.PathValue("partNumber"))
	if err != nil {
		http.Error(w, "invalid part number", http.StatusBadRequest)
		return
	}

	objectKey := session.ID.String() + filepath.Ext(session.FileName)

	metaData, err := h.storage.UploadPart(r.Context(), objectKey, session.S3UploadID, partNum, r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	chunk := &repository.ChunkState{
		SessionID:  session.ID,
		PartNumber: metaData.PartNumber,
		ETag:       &metaData.ETag,
		Status:     repository.ChunkSuccess,
	}

	if err := h.repo.UpsertChunkState(r.Context(), chunk); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// HandleComplete assembles the uploaded parts into the final file.
// Method: POST /upload/{uploadId}/complete
func (h *UploadHandler) HandleComplete(w http.ResponseWriter, r *http.Request) {
	// 1. Hydrate session from DB using the ID in the URL.
	sessionID, err := uuid.Parse(r.PathValue("uploadId"))
	if err != nil {
		http.Error(w, "invalid session ID", http.StatusBadRequest)
		return
	}

	session, err := h.repo.GetSessionByID(r.Context(), sessionID)
	if err != nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	objectKey := session.ID.String() + filepath.Ext(session.FileName)

	// 2. Fetch the verified chunk list from the DB (Server-Side Source of Truth).
	chunks, err := h.repo.GetChunksBySessionID(r.Context(), session.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// 3. Map DB chunk records to S3 PartMetadata struct.
	var parts []storage.PartMetadata
	for _, chunk := range chunks {
		if chunk.Status == repository.ChunkSuccess && chunk.ETag != nil {
			parts = append(parts, storage.PartMetadata{
				PartNumber: chunk.PartNumber,
				ETag:       *chunk.ETag,
			})
		}
	}

	// 4. Instruct S3 to stitch the parts together.
	if err := h.storage.CompleteMultipartUpload(r.Context(), objectKey, session.S3UploadID, parts); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// 5. Mark upload as officially done in Postgres.
	if err := h.repo.UpdateSessionStatus(r.Context(), repository.StatusCompleted, session.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// 6. Push event to Redis so the AI worker wakes up and analyzes the file.
	payload, _ := json.Marshal(map[string]string{"file_id": session.ID.String()})
	if err := h.rdb.LPush(r.Context(), "ai:analysis:queue", payload).Err(); err != nil {
		// ponytail: we log the error (or ignore it here) but DO NOT fail the HTTP request.
		// The user's file is safe. AI processing is async and can be retried later.
	}

	w.WriteHeader(http.StatusOK)
}

// HandleStatus checks which parts have been successfully uploaded (Reconciliation).
// The client calls this after reconnecting to figure out which parts to skip and which to re-upload.
// Method: GET /upload/{uploadId}/status
func (h *UploadHandler) HandleStatus(w http.ResponseWriter, r *http.Request) {
	// 1. Hydrate session from DB using the ID in the URL.
	sessionID, err := uuid.Parse(r.PathValue("uploadId"))
	if err != nil {
		http.Error(w, "invalid session ID", http.StatusBadRequest)
		return
	}

	session, err := h.repo.GetSessionByID(r.Context(), sessionID)
	if err != nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	// 2. Fetch every recorded chunk for this session from Postgres.
	chunks, err := h.repo.GetChunksBySessionID(r.Context(), session.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// 3. Filter down to only the successfully uploaded part numbers.
	// make([]int, 0) ensures JSON encodes as [] instead of null when no parts exist yet.
	successChunks := make([]int, 0)
	for _, chunk := range chunks {
		if chunk.Status == repository.ChunkSuccess {
			successChunks = append(successChunks, chunk.PartNumber)
		}
	}

	// 4. Return session status and the list of completed parts.
	// Client compares this against its own total part list to determine what to re-upload.
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"status":         session.Status,
		"uploaded_parts": successChunks,
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}
