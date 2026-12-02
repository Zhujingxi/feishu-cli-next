package model

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

func TestProviders_ToolCallAndTokenAccounting(t *testing.T) {
	t.Run("openai", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"choices":[{"finish_reason":"tool_calls","message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"run_cli","arguments":"{\"command\":\"lark-cli calendar +agenda\"}"}}]}}],
				"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150,"prompt_tokens_details":{"cached_tokens":40}}
			}`))
		}))
		defer srv.Close()

		p, err := New(spec.ModelConfig{Name: "m-oai", Provider: "openai", Model: "gpt-4o-mini", BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := p.Chat(context.Background(), ChatRequest{
			System:   "sys",
			Messages: []Message{{Role: "user", Content: "hi"}},
			Tools:    []ToolDef{{Name: "run_cli", Parameters: map[string]any{"type": "object"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "run_cli" {
			t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
		}
		if resp.Usage.InputTokens != 120 || resp.Usage.CachedTokens != 40 || resp.Usage.TotalTokens != 150 {
			t.Fatalf("unexpected usage: %+v", resp.Usage)
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"stop_reason":"tool_use",
				"content":[{"type":"tool_use","id":"tu_1","name":"run_cli","input":{"command":"lark-cli im --help"}}],
				"usage":{"input_tokens":80,"cache_read_input_tokens":20,"output_tokens":25}
			}`))
		}))
		defer srv.Close()

		p, err := New(spec.ModelConfig{Name: "m-ant", Provider: "anthropic", Model: "claude-haiku", BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := p.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 1 || resp.Usage.InputTokens != 100 || resp.Usage.CachedTokens != 20 {
			t.Fatalf("unexpected anthropic resp: %+v", resp)
		}
	})

	t.Run("gemini", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"candidates":[{"finishReason":"STOP","content":{"parts":[{"functionCall":{"name":"run_cli","args":{"command":"lark-cli task +get-my-tasks"}}}]}}],
				"usageMetadata":{"promptTokenCount":90,"candidatesTokenCount":15,"cachedContentTokenCount":10,"totalTokenCount":105}
			}`))
		}))
		defer srv.Close()

		p, err := New(spec.ModelConfig{Name: "m-gem", Provider: "gemini", Model: "gemini-2.5-flash", BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := p.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 1 || resp.Usage.TotalTokens != 105 || resp.Usage.CachedTokens != 10 {
			t.Fatalf("unexpected gemini resp: %+v", resp)
		}
	})
}
