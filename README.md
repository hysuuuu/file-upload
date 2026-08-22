# Robust Multipart: Distributed Large File Upload System

## Background

Most file upload projects stop at the happy path. The frontend chunks the file, the backend receives it, and the file gets assembled. But in a real production environment, the real challenges are network jitter, client crashes, and concurrent write conflicts.

This project builds a highly available, fault-tolerant file upload system. It handles data inconsistencies by relying on the backend database instead of client-side local storage. It also works around edge cases in underlying storage APIs.

## Core Objectives

1. **Server-Side Source of Truth:** We do not trust the client's local storage to resume uploads. The backend and relational database verify the state for resumable uploads.
2. **Concurrency Control:** S3 defaults to last writer wins. We fix this by implementing distributed locks and unique key strategies at the application layer.
3. **Idempotency and Resilience:** Distributed storage APIs sometimes return an HTTP 200 while actually throwing an error. We defend against this trap to guarantee data consistency.

## Tech Stack and Choices

| Module | Technology | Rationale |
| :--- | :--- | :--- |
| **Backend** | Go | Handles high concurrency and I/O heavy requests well using goroutines. |
| **Database** | PostgreSQL | We need ACID guarantees to keep the upload session table and the chunk state table consistent. |
| **Cache & Lock** | Redis | Handles distributed locks for concurrent uploads and queues background tasks. |
| **Storage** | MinIO / AWS S3 | MinIO matches the S3 API, letting us test failures locally before switching to AWS S3. |
| **AI Processing** | Gemini API | Asynchronously analyzes uploaded files to generate summaries and tags. |

## Core Workflows

### 1. State Reconciliation and Resumable Uploads

When a disconnected client reconnects, it asks the backend for the current status (`GET /upload/{uploadId}/status`). The backend returns a list of successfully received parts. The client then uploads only the missing chunks.

To prevent clients from resuming a file they modified while offline, they must provide a whole file fingerprint (size and timestamp, or a fast hash) during the initiate and status requests. The backend rejects the resume attempt if the fingerprint changes, forcing a clean start.

### 2. Data Integrity Validation

Clients attach an MD5 checksum header when transmitting each part. Instead of hashing the stream in memory, the backend passes this header directly to S3. S3 calculates the hash of the stream it receives and cross checks it. If it mismatches, S3 rejects it. The backend saves this checksum in the database for a final logical verification when assembling the file.

### 3. Race Condition Defense and UUID Isolation

If two users upload different files named `avatar.png`, they shouldn't overwrite each other. We handle this by generating a UUID (`UploadSessionID`) for every upload and using it as the S3 object key. The original filename is just stored in the database as metadata.

Race conditions can still happen within a single upload, though. If a flaky connection causes a client to fire off two "Complete" requests at the same time, the backend might try to assemble the file twice. To stop this, we use a Redis lock keyed to the `UploadSessionID`. We only grab this lock during state transitions like `Complete` or `Abort`. This protects the session from concurrent retries, but leaves the actual chunk uploads (`UploadPart`) completely lock-free so they stay fast. Any request that fails to get the lock gets an HTTP 409 Conflict immediately.

### 4. Garbage Collection (Deferred)

We decided to defer building a custom background worker to clean up incomplete uploads. For the MVP, we rely on native S3 bucket lifecycle policies to automatically abort orphaned multipart uploads after a set number of days.

### 5. S3 Error Verification

The S3 `CompleteMultipartUpload` API can occasionally return an HTTP 200 OK status while hiding a failure in the XML body. To mitigate this, the backend makes an explicit `HeadObject` call right after completing the upload. If the object does not exist, the backend marks the upload as failed.

### 6. Asynchronous AI Agent

After a file finishes uploading, the API server publishes the `SessionID` to a Redis queue. A background pool of AI workers listens on this queue. Sending only the ID (a thin payload) ensures the worker fetches the absolute latest file metadata from PostgreSQL. The worker downloads the file from S3, calls the Gemini API to get a summary and tags, and writes the results back to the database.
