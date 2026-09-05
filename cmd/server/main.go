package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"net/http"
	"os/signal"
	"syscall"

	"file-upload/internal/api"
	"file-upload/internal/repository"
	"file-upload/internal/service"
	"file-upload/internal/storage"
	"file-upload/internal/worker"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"
	"github.com/redis/go-redis/v9"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// ── 1. PostgreSQL ───────────────────────────────────────────────────────────
	dbDSN := os.Getenv("DB_DSN")
	if dbDSN == "" {
		dbDSN = "postgres://user:password@localhost:5432/file_upload?sslmode=disable"
	}
	db, err := sqlx.Connect("postgres", dbDSN)
	if err != nil {
		log.Fatalf("Failed to connect to PostgreSQL: %v", err)
	}
	defer db.Close()
	fmt.Println("✓ PostgreSQL connected")

	// ── 2. Redis ────────────────────────────────────────────────────────────────
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379/0"
	}
	opt, err := redis.ParseURL(redisURL)
	if err != nil {
		log.Fatalf("Failed to parse Redis URL: %v", err)
	}
	rdb := redis.NewClient(opt)
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("Failed to connect to Redis: %v", err)
	}
	defer rdb.Close()
	fmt.Println("✓ Redis connected")

	// ── 3. MinIO / S3 ───────────────────────────────────────────────────────────
	s3Endpoint := os.Getenv("S3_ENDPOINT")
	if s3Endpoint == "" {
		s3Endpoint = "http://localhost:9000"
	}
	s3AccessKey := os.Getenv("S3_ACCESS_KEY")
	if s3AccessKey == "" {
		s3AccessKey = "minioadmin"
	}
	s3SecretKey := os.Getenv("S3_SECRET_KEY")
	if s3SecretKey == "" {
		s3SecretKey = "minioadmin"
	}
	s3Bucket := os.Getenv("S3_BUCKET")
	if s3Bucket == "" {
		s3Bucket = "uploads"
	}

	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(s3AccessKey, s3SecretKey, "")),
		config.WithEndpointResolverWithOptions(aws.EndpointResolverWithOptionsFunc(
			func(svc, region string, opts ...interface{}) (aws.Endpoint, error) {
				return aws.Endpoint{URL: s3Endpoint, HostnameImmutable: true}, nil
			})),
	)
	if err != nil {
		log.Fatalf("Unable to load AWS SDK config: %v", err)
	}

	s3Client := s3.NewFromConfig(cfg)
	if _, err := s3Client.ListBuckets(ctx, &s3.ListBucketsInput{}); err != nil {
		log.Fatalf("Failed to connect to MinIO: %v", err)
	}
	fmt.Println("✓ MinIO connected")

	// ── 4. Repository & Storage layers ─────────────────────────────────────────
	analysisRepo := repository.NewPostgresAnalysisRepository(db)
	uploadRepo := repository.NewPostgresUploadRepository(db)
	stor := storage.NewS3Storage(s3Client, s3Bucket)

	// ── 5. AI Service ───────────────────────────────────────────────────────────
	// GEMINI_API_KEY is required for real LLM analysis.
	// Set USE_MOCK_AI=true in .env to use MockAIService instead (for local testing without API costs).
	var aiSvc service.AIService
	if os.Getenv("USE_MOCK_AI") == "true" {
		log.Println("⚠  Using MockAIService — set USE_MOCK_AI=false and GEMINI_API_KEY for real analysis")
		aiSvc = service.NewMockAIService()
	} else {
		geminiKey := os.Getenv("GEMINI_API_KEY")
		if geminiKey == "" {
			log.Fatal("GEMINI_API_KEY environment variable is required (or set USE_MOCK_AI=true for local testing)")
		}
		aiSvc, err = service.NewGeminiAIService(ctx, geminiKey)
		if err != nil {
			log.Fatalf("Failed to initialize Gemini AI service: %v", err)
		}
		fmt.Println("✓ Gemini AI service initialized")
	}

	// ── 6. AI Worker Pool ───────────────────────────────────────────────────────
	// Queue name must match what the upload completion handler pushes to.
	const queueName = "ai:analysis:queue"
	const workerCount = 3 // Tune based on Gemini API quota and server CPU

	aiWorker := worker.NewAIWorker(stor, aiSvc, analysisRepo, uploadRepo, rdb, queueName)
	aiWorker.Start(ctx, workerCount)

	fmt.Println("✓ Robust Multipart Upload System initialized — AI Worker pool running")

	// ── 7. HTTP Server & Probes ─────────────────────────────────────────────────
	mux := http.NewServeMux()
	
	uploadHandler := api.NewUploadHandler(uploadRepo, stor, rdb)
	api.SetupRoutes(mux, uploadHandler)
	
	// Liveness probe
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})
	
	// Readiness probe
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := db.Ping(); err != nil {
			http.Error(w, "db not ready", http.StatusServiceUnavailable)
			return
		}
		if err := rdb.Ping(r.Context()).Err(); err != nil {
			http.Error(w, "redis not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ready"))
	})

	server := &http.Server{
		Addr:    ":8080",
		Handler: mux,
	}

	go func() {
		log.Println("Starting HTTP server on :8080...")
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server failed: %v", err)
		}
	}()

	// ── 8. Graceful shutdown ────────────────────────────────────────────────────
	// Block until SIGINT (Ctrl+C) or SIGTERM (Docker/K8s stop signal).
	<-ctx.Done()

	log.Println("Shutdown signal received — stopping services...")
	if err := server.Shutdown(context.Background()); err != nil {
		log.Printf("HTTP server shutdown error: %v", err)
	}
	aiWorker.Stop() // Wait for in-flight tasks to complete.
	log.Println("Server shut down cleanly.")
}
