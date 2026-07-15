package service

import (
	"context"
	"encoding/json"
	"fmt"

	"google.golang.org/genai"
)

// maxContextChars is the soft cap on preprocessed text injected into the prompt.
//
// gemini-2.5-flash supports ~1M tokens, but injecting extremely large documents
// increases latency and cost significantly. We truncate at ~100k characters (~25k tokens),
// which covers the meaningful content of almost all business documents.
// For documents that exceed this, consider chunking strategies in the future.
const maxContextChars = 100_000

// AnalysisResult represents the structured response expected from the LLM.
type AnalysisResult struct {
	Summary string   `json:"summary"`
	Tags    []string `json:"tags"`
}

// AIService defines the interface for interacting with the Language Model.
type AIService interface {
	// AnalyzeFile processes file contents and extracts a summary along with semantic tags.
	AnalyzeFile(ctx context.Context, fileContent []byte, fileName string) (*AnalysisResult, error)
}

// GeminiAIService is a concrete implementation of AIService using the official Gemini Go SDK.
//
// The client is thread-safe and reused across all concurrent AIWorker goroutines.
type GeminiAIService struct {
	client *genai.Client
	model  string
}

// NewGeminiAIService initialises a Gemini AI service using the official Go SDK.
func NewGeminiAIService(ctx context.Context, apiKey string) (*GeminiAIService, error) {
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:  apiKey,
		Backend: genai.BackendGeminiAPI,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create Gemini client: %w", err)
	}

	return &GeminiAIService{
		client: client,
		// gemini-2.5-flash: fast and cost-effective for document analysis tasks.
		// Switch to gemini-2.5-pro for richer reasoning on complex/dense documents.
		model: "gemini-2.5-flash",
	}, nil
}

// AnalyzeFile implements the AIService interface.
//
// Pipeline:
//  1. Preprocess — route file bytes through the appropriate format handler
//     (CSV→Markdown table, PDF→extracted text, DOCX→parsed paragraphs, etc.)
//     This is the core defence against LLM hallucinations caused by raw binary
//     or poorly structured text entering the context window.
//  2. Truncate — soft-cap the processed text to maxContextChars to control
//     latency and API cost on unusually large documents.
//  3. Prompt — inject the structured text into a strict JSON-output prompt.
//  4. Parse — unmarshal the Structured Output response directly into AnalysisResult.
func (s *GeminiAIService) AnalyzeFile(ctx context.Context, fileContent []byte, fileName string) (*AnalysisResult, error) {
	// ── Step 1: Preprocess ────────────────────────────────────────────────────
	processedText, err := PreprocessDocument(fileContent, fileName)
	if err != nil {
		return nil, fmt.Errorf("preprocessing failed for '%s': %w", fileName, err)
	}

	if processedText == "" {
		return nil, fmt.Errorf("preprocessor returned empty content for '%s' — file may be blank", fileName)
	}

	// ── Step 2: Truncate ──────────────────────────────────────────────────────
	// Add a visible truncation notice so the LLM knows the content was cut off,
	// preventing it from fabricating a "complete" summary of missing content.
	if len(processedText) > maxContextChars {
		processedText = processedText[:maxContextChars] +
			"\n\n[... content truncated at 100,000 characters — document continues beyond this point ...]"
	}

	// ── Step 3: Build prompt ──────────────────────────────────────────────────
	prompt := fmt.Sprintf(
		`You are a document analysis assistant. You will be given the extracted text content of a file.
Your task is to analyze it and respond ONLY with a valid JSON object — no markdown fences, no extra text.

The JSON must have exactly these two keys:
- "summary": a concise 2-4 sentence summary capturing the main purpose and key points
- "tags":    an array of 3-8 relevant keyword strings (lowercase, single words or short phrases)

File name: %s

Document content:
---
%s
---`, fileName, processedText)

	// ── Step 4: Call Gemini API ───────────────────────────────────────────────
	// ResponseMIMEType enforces JSON output at the API level, preventing the model
	// from wrapping the response in ```json ... ``` markdown blocks.
	result, err := s.client.Models.GenerateContent(ctx, s.model,
		genai.Text(prompt),
		&genai.GenerateContentConfig{
			ResponseMIMEType: "application/json",
		},
	)
	if err != nil {
		return nil, fmt.Errorf("gemini API request failed: %w", err)
	}

	if len(result.Candidates) == 0 || len(result.Candidates[0].Content.Parts) == 0 {
		return nil, fmt.Errorf("gemini returned an empty response with no candidates")
	}

	responseText := result.Candidates[0].Content.Parts[0].Text

	// ── Step 5: Unmarshal ─────────────────────────────────────────────────────
	var analysis AnalysisResult
	if err := json.Unmarshal([]byte(responseText), &analysis); err != nil {
		return nil, fmt.Errorf("failed to parse gemini JSON response: %w\nraw response: %s", err, responseText)
	}

	return &analysis, nil
}
