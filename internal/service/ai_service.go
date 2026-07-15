package service

import (
	"context"
	"encoding/json"
	"fmt"

	"google.golang.org/genai"
)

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
// We use the google.golang.org/genai SDK (v1.63.0+) which wraps the Generative Language API.
// The client is thread-safe and reusable across multiple goroutines.
type GeminiAIService struct {
	client *genai.Client
	model  string
}

// NewGeminiAIService initializes a Gemini AI service using the official Go SDK.
//
// The SDK handles authentication via the GEMINI_API_KEY environment variable,
// or you can pass the key explicitly using genai.NewClient(ctx, &genai.ClientConfig{APIKey: key}).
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
		// gemini-2.5-flash is optimised for fast, cost-effective analysis tasks.
		// Switch to gemini-2.5-pro for richer reasoning on complex documents.
		model: "gemini-2.5-flash",
	}, nil
}

// AnalyzeFile implements the AIService interface.
//
// Strategy: We ask Gemini to respond with a strict JSON schema (Structured Output).
// This avoids fragile regex parsing of free-form LLM text and gives us type-safe deserialization.
//
// For binary files (images, PDFs), you would use the Gemini File API or inline base64 Parts
// instead of passing raw bytes as text. This implementation handles text-based content.
func (s *GeminiAIService) AnalyzeFile(ctx context.Context, fileContent []byte, fileName string) (*AnalysisResult, error) {
	// Build the prompt. We embed the raw file content as text.
	// For binary files, use genai.Part with InlineData instead.
	prompt := fmt.Sprintf(
		`You are an AI assistant that analyzes uploaded files.
Analyze the following content from the file named "%s".
Respond ONLY with a valid JSON object containing exactly two keys:
- "summary": a concise 2-3 sentence summary of the content
- "tags": an array of 3-7 relevant keyword strings

File content:
---
%s
---`, fileName, string(fileContent))

	// GenerateContent sends a single-turn request to the Gemini API.
	// We configure response_mime_type to force JSON output — this is the
	// "Structured Output" approach that avoids markdown-wrapped JSON responses.
	result, err := s.client.Models.GenerateContent(ctx, s.model,
		genai.Text(prompt),
		&genai.GenerateContentConfig{
			// Forcing JSON mime type ensures the model skips markdown code fences.
			ResponseMIMEType: "application/json",
		},
	)
	if err != nil {
		return nil, fmt.Errorf("gemini API request failed: %w", err)
	}

	// Extract text from the first candidate's first part.
	// The Gemini SDK may return multiple candidates; we always use the primary one.
	if len(result.Candidates) == 0 || len(result.Candidates[0].Content.Parts) == 0 {
		return nil, fmt.Errorf("gemini returned empty response with no candidates")
	}

	responseText := result.Candidates[0].Content.Parts[0].Text

	// Unmarshal the structured JSON response into our AnalysisResult type.
	var analysis AnalysisResult
	if err := json.Unmarshal([]byte(responseText), &analysis); err != nil {
		return nil, fmt.Errorf("failed to parse gemini JSON response: %w (raw: %s)", err, responseText)
	}

	return &analysis, nil
}
