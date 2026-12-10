package analysis

import (
	"context"
	"errors"
)

var ErrInvalidSource = errors.New("source could not be analyzed")

type Request struct {
	Filename string `json:"filename"`
	Language string `json:"language"`
	Source   string `json:"source"`
}

type Finding struct {
	Code           string  `json:"code"`
	Description    string  `json:"description"`
	Line           *int    `json:"line"`
	Column         *int    `json:"column"`
	Recommendation *string `json:"recommendation"`
	Detail         *string `json:"detail"`
}

type FunctionMetrics struct {
	Name       string `json:"name"`
	Line       int    `json:"line"`
	Complexity int    `json:"complexity"`
	Length     int    `json:"length"`
	Nesting    int    `json:"nesting"`
}

type Syntax struct {
	Valid bool `json:"valid"`
}

type Metrics struct {
	Functions            []FunctionMetrics `json:"functions"`
	MaintainabilityIndex *float64          `json:"maintainability_index"`
}

type ManualReview struct {
	Required bool     `json:"required"`
	Reasons  []string `json:"reasons"`
}

type AIAnalysis struct {
	Status             string   `json:"status"`
	AIProbability      *float64 `json:"ai_probability"`
	ConditionalAIRatio *float64 `json:"conditional_ai_ratio"`
	EstimatedAIRatio   *float64 `json:"estimated_ai_ratio"`
	ModelVersion       *string  `json:"model_version"`
}

type Report struct {
	Filename     string       `json:"filename"`
	Syntax       Syntax       `json:"syntax"`
	Metrics      Metrics      `json:"metrics"`
	Findings     []Finding    `json:"findings"`
	ManualReview ManualReview `json:"manual_review"`
	AIAnalysis   AIAnalysis   `json:"ai_analysis"`
}

type Analyzer interface {
	Analyze(context.Context, Request) (Report, error)
}
