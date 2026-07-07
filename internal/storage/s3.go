package storage

import (
	"context"
	"io"
	"sort"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type s3Storage struct {
	client *s3.Client
	bucket string
}

// NewS3Storage creates a new storage implementation using the AWS S3 SDK.
func NewS3Storage(client *s3.Client, bucket string) Storage {
	return &s3Storage{
		client: client,
		bucket: bucket,
	}
}

// InitiateMultipartUpload starts a new multipart upload session in S3 and returns the UploadID.
func (s *s3Storage) InitiateMultipartUpload(ctx context.Context, fileName string) (uploadID string, err error) {
	input := &s3.CreateMultipartUploadInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(fileName),
	}

	resp, err := s.client.CreateMultipartUpload(ctx, input)
	if err != nil {
		return "", err
	}

	return aws.ToString(resp.UploadId), nil
}

// UploadPart uploads a single chunk of data to S3 and returns the uploaded part's metadata (PartNumber and ETag).
func (s *s3Storage) UploadPart(ctx context.Context, fileName string, uploadID string, partNumber int, body io.Reader) (PartMetadata, error) {
	input := &s3.UploadPartInput{
		Bucket:     aws.String(s.bucket),
		Key:        aws.String(fileName),
		PartNumber: aws.Int32(int32(partNumber)),
		UploadId:   aws.String(uploadID),
		Body:       body,
	}

	resp, err := s.client.UploadPart(ctx, input)
	if err != nil {
		return PartMetadata{}, err
	}

	return PartMetadata{
		PartNumber: partNumber,
		ETag:       aws.ToString(resp.ETag),
	}, nil
}

// CompleteMultipartUpload aggregates all uploaded parts, sorts them, and merges them into the final file in S3.
func (s *s3Storage) CompleteMultipartUpload(ctx context.Context, fileName string, uploadID string, parts []PartMetadata) error {
	var completedParts []types.CompletedPart
	for _, part := range parts {
		completedParts = append(completedParts, types.CompletedPart{
			PartNumber: aws.Int32(int32(part.PartNumber)),
			ETag:       aws.String(part.ETag),
		})
	}

	sort.Slice(completedParts, func(i, j int) bool {
		return *completedParts[i].PartNumber < *completedParts[j].PartNumber
	})

	input := &s3.CompleteMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(fileName),
		UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: completedParts,
		},
	}

	_, err := s.client.CompleteMultipartUpload(ctx, input)
	return err
}

// AbortMultipartUpload cancels the session and deletes all uploaded parts to avoid orphan storage costs.
func (s *s3Storage) AbortMultipartUpload(ctx context.Context, fileName string, uploadID string) error {
	input := &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(fileName),
		UploadId: aws.String(uploadID),
	}

	_, err := s.client.AbortMultipartUpload(ctx, input)
	return err
}
