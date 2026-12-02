package model

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// Message is the provider-agnostic chat message format used by built-in harnesses.
type Message struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
}

// ToolDef declares a callable tool using JSON Schema parameters.
type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToolCall represents one model-initiated tool invocation.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ChatRequest is passed to a Provider for one LLM generation turn.
type ChatRequest struct {
	System          string
	Messages        []Message
	Tools           []ToolDef
	Temperature     *float64
	MaxOutputTokens int
}

// ChatResponse is the normalized provider response for one LLM turn.
type ChatResponse struct {
	Content      string
	ToolCalls    []ToolCall
	Usage        spec.TokenUsage
	FinishReason string
	LatencyMs    int64
}

// Provider abstracts an LLM inference endpoint (OpenAI-compatible, Anthropic, Gemini, mock, etc.).
type Provider interface {
	Name() string
	Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error)
}

// Factory constructs a Provider from a ModelConfig.
type Factory func(cfg spec.ModelConfig) (Provider, error)

var (
	regMu     sync.RWMutex
	factories = map[string]Factory{}
)

// Register adds a named provider factory so users can plug in new LLM backends cleanly.
func Register(providerType string, fn Factory) {
	regMu.Lock()
	defer regMu.Unlock()
	factories[strings.ToLower(strings.TrimSpace(providerType))] = fn
}

// New instantiates a Provider for cfg. Returns nil, nil for provider="external"
// (when an external agent harness such as claude-code or codex manages model calls itself).
func New(cfg spec.ModelConfig) (Provider, error) {
	key := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if key == "external" {
		return nil, nil
	}
	regMu.RLock()
	fn, ok := factories[key]
	regMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown model provider %q (registered: %s)", cfg.Provider, strings.Join(RegisteredProviders(), ", "))
	}
	return fn(cfg)
}

// RegisteredProviders returns all registered provider type names.
func RegisteredProviders() []string {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]string, 0, len(factories))
	for k := range factories {
		out = append(out, k)
	}
	return out
}
