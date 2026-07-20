package storage

import (
	"context"
	"io"
	"time"
)

// PartMetadata represents the result of a successful part upload.
type PartMetadata struct {
	PartNumber int
	ETag       string
}

// Storage defines the interface for interacting with object storage.
type Storage interface {
	// InitiateMultipartUpload starts a new multipart upload session in S3.
	// Returns the S3-generated UploadID.
	InitiateMultipartUpload(ctx context.Context, objectKey string) (uploadID string, err error)

	// UploadPart uploads a single chunk of data to S3.
	// It should take the part number, upload ID, and the data stream.
	UploadPart(ctx context.Context, objectKey string, uploadID string, partNumber int, body io.Reader) (PartMetadata, error)

	// CompleteMultipartUpload assembles all uploaded parts into the final file.
	CompleteMultipartUpload(ctx context.Context, objectKey string, uploadID string, parts []PartMetadata) error

	// AbortMultipartUpload cancels the upload and cleans up any uploaded parts.
	// Crucial for the Garbage Collection (GC) workflow.
	AbortMultipartUpload(ctx context.Context, objectKey string, uploadID string) error

	// GetObject downloads a stored file from S3/MinIO and returns a streaming ReadCloser.
	// Caller MUST close the returned ReadCloser to avoid connection leaks.
	// Used by the AI Worker to read file content before passing it to the LLM.
	GetObject(ctx context.Context, objectKey string) (io.ReadCloser, error)

	// GeneratePresignedURL creates a temporary, publicly accessible URL for an object.
	// The URL expires after the given TTL. Used as an alternative to streaming for
	// LLM APIs that can fetch remote URLs directly (e.g. Gemini File API).
	GeneratePresignedURL(ctx context.Context, objectKey string, ttl time.Duration) (string, error)
}
