package api

import (
	"net/http"
)

// SetupRoutes registers all upload API routes using Go 1.22+ ServeMux patterns.
func SetupRoutes(mux *http.ServeMux, handler *UploadHandler) {
	// 1. Initiate upload
	mux.HandleFunc("POST /upload/initiate", handler.HandleInitiate)

	// 2. Upload part (chunk)
	mux.HandleFunc("PUT /upload/{uploadId}/part/{partNumber}", handler.HandleUploadPart)

	// 3. Complete upload
	mux.HandleFunc("POST /upload/{uploadId}/complete", handler.HandleComplete)

	// 4. Check status (Reconciliation)
	mux.HandleFunc("GET /upload/{uploadId}/status", handler.HandleStatus)
}
