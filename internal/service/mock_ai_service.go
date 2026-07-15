package service

import (
	"context"
	"fmt"
	"time"
)

// MockAIService is a fallback helper for local testing without incurring API costs.
// Useful during integration testing of the Worker pipeline before plugging in Gemini.
type MockAIService struct{}

func NewMockAIService() *MockAIService {
	return &MockAIService{}
}

func (m *MockAIService) AnalyzeFile(_ context.Context, fileContent []byte, fileName string) (*AnalysisResult, error) {
	// Simulate LLM processing latency for realistic integration testing.
	time.Sleep(500 * time.Millisecond)

	tags := []string{"processed", "mock-analysis"}
	if len(fileContent) > 1024*1024 {
		tags = append(tags, "large-file")
	} else if len(fileContent) > 1024 {
		tags = append(tags, "medium-file")
	} else {
		tags = append(tags, "small-file")
	}

	return &AnalysisResult{
		Summary: fmt.Sprintf("Mock summary for '%s'. Processed %d bytes of content.", fileName, len(fileContent)),
		Tags:    tags,
	}, nil
}
