1.  storage.go: Defines the Storage interface.
    - It includes a PartMetadata struct to pass around the ETag and PartNumber, which are the two critical pieces of
      information returned by S3 after a successful chunk upload.
    - I've outlined the 4 core S3 multipart operations as interface methods.
2.  s3.go: Provides the S3-compatible implementation.
    - It expects an \*s3.Client (which you've already initialized in main.go) and a bucket name.
    - I've added hints for which S3 SDK inputs to use (e.g., CreateMultipartUploadInput,
      CompleteMultipartUploadInput).
