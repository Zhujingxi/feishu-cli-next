package spec

import "time"

// TurnCategory classifies where tokens and turns are spent during an agent run.
type TurnCategory string

const (
	TurnDiscovery TurnCategory = "discovery" // skills / --help / schema / find
	TurnExecution TurnCategory = "execution" // actual Feishu API or workspace action
	TurnRetry     TurnCategory = "retry"     // recovery after a failed CLI call
	TurnSynthesis TurnCategory = "synthesis" // final answer generation with no tool calls
)

// TokenUsage captures normalized token accounting across providers and harnesses.
type TokenUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	CachedTokens int `json:"cached_tokens,omitempty"`
	TotalTokens  int `json:"total_tokens"`
}

// Add accumulates another TokenUsage into u.
func (u *TokenUsage) Add(other TokenUsage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CachedTokens += other.CachedTokens
	if other.TotalTokens > 0 {
		u.TotalTokens += other.TotalTokens
	} else {
		u.TotalTokens += other.InputTokens + other.OutputTokens
	}
}

// ToolCallRecord logs one CLI/tool invocation executed by a harness.
type ToolCallRecord struct {
	TurnIndex   int          `json:"turn_index"`
	ToolName    string       `json:"tool_name"`
	Command     string       `json:"command"`
	Category    TurnCategory `json:"category"`
	ExitCode    int          `json:"exit_code"`
	DurationMs  int64        `json:"duration_ms"`
	StdoutBytes int          `json:"stdout_bytes"`
	StderrBytes int          `json:"stderr_bytes"`
	StdoutEstTk int          `json:"stdout_est_tokens"`
	StderrEstTk int          `json:"stderr_est_tokens"`
	ErrorType   string       `json:"error_type,omitempty"`
	ErrorSub    string       `json:"error_subtype,omitempty"`
	Failed      bool         `json:"failed"`
	StdoutHead  string       `json:"stdout_head,omitempty"`
	StderrHead  string       `json:"stderr_head,omitempty"`
}

// TurnRecord records one model turn and its token/latency breakdown.
type TurnRecord struct {
	Index      int          `json:"index"`
	Category   TurnCategory `json:"category"`
	Usage      TokenUsage   `json:"usage"`
	LLMMs      int64        `json:"llm_ms"`
	ToolMs     int64        `json:"tool_ms"`
	ToolCalls  int          `json:"tool_calls"`
	FailedTool int          `json:"failed_tools"`
}

// HTTPRecord captures one real or replayed HTTP exchange observed by the proxy.
type HTTPRecord struct {
	Timestamp     time.Time `json:"timestamp"`
	Method        string    `json:"method"`
	Host          string    `json:"host"`
	Path          string    `json:"path"`
	Query         string    `json:"query,omitempty"`
	StatusCode    int       `json:"status_code"`
	DurationMs    int64     `json:"duration_ms"`
	RequestBytes  int       `json:"request_bytes"`
	ResponseBytes int       `json:"response_bytes"`
	Identity      string    `json:"identity,omitempty"` // "user" | "bot" | "unknown"
	Blocked       bool      `json:"blocked,omitempty"`
	BlockReason   string    `json:"block_reason,omitempty"`
	RequestBody   string    `json:"request_body,omitempty"`
	ResponseBody  string    `json:"response_body,omitempty"`
}

// CheckResult is the deterministic outcome of one Scenario CheckSpec.
type CheckResult struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Passed  bool   `json:"passed"`
	Details string `json:"details,omitempty"`
}

// TrialResult is the complete, serializable record of one (Target x Harness x Model x Scenario x Trial) run.
type TrialResult struct {
	RunID         string                      `json:"run_id"`
	Timestamp     time.Time                   `json:"timestamp"`
	Target        string                      `json:"target"`
	Harness       string                      `json:"harness"`
	Model         string                      `json:"model"`
	ModelTier     string                      `json:"model_tier"`
	Backend       string                      `json:"backend"`
	ScenarioID    string                      `json:"scenario_id"`
	Suite         string                      `json:"suite"`
	TrialIndex    int                         `json:"trial_index"`
	Skipped       bool                        `json:"skipped,omitempty"`
	SkipReason    string                      `json:"skip_reason,omitempty"`
	Passed        bool                        `json:"passed"`
	Error         string                      `json:"error,omitempty"`
	FinalAnswer   string                      `json:"final_answer,omitempty"`
	WallTimeMs    int64                       `json:"wall_time_ms"`
	LLMMs         int64                       `json:"llm_ms"`
	CLIMs         int64                       `json:"cli_ms"`
	Turns         int                         `json:"turns"`
	ToolCalls     int                         `json:"tool_calls"`
	FailedCalls   int                         `json:"failed_calls"`
	Tokens        TokenUsage                  `json:"tokens"`
	MinimalTokens int                         `json:"minimal_tokens"`
	ToolTokens    int                         `json:"tool_tokens"`
	CLIIOTokens   int                         `json:"cli_io_tokens"`
	TokensByCat   map[TurnCategory]TokenUsage `json:"tokens_by_category,omitempty"`
	TurnRecords   []TurnRecord                `json:"turn_records,omitempty"`
	ToolRecords   []ToolCallRecord            `json:"tool_records,omitempty"`
	HTTPTrace     []HTTPRecord                `json:"http_trace,omitempty"`
	Checks        []CheckResult               `json:"checks,omitempty"`
	CleanupError  string                      `json:"cleanup_error,omitempty"`
}

func (r *TrialResult) AccountTokens(prompt string) {
	r.MinimalTokens = min(r.Tokens.TotalTokens, EstimateTokens(prompt)+EstimateTokens(r.FinalAnswer))
	r.ToolTokens = r.Tokens.TotalTokens - r.MinimalTokens
	r.CLIIOTokens = 0
	for _, call := range r.ToolRecords {
		r.CLIIOTokens += call.StdoutEstTk + call.StderrEstTk
	}
}

// EstimateTokens gives a fast, deterministic BPE-like token estimate for ASCII + CJK text
// so payload metrics stay reproducible without external tokenizer binaries.
func EstimateTokens(s string) int {
	if len(s) == 0 {
		return 0
	}
	var asciiChars, nonASCIIRunes int
	for _, r := range s {
		if r < 128 {
			asciiChars++
		} else {
			nonASCIIRunes++
		}
	}
	// English/JSON averages ~3.8 chars/token; CJK averages ~1.5 tokens/rune.
	est := (asciiChars*10+37)/38 + (nonASCIIRunes*3+1)/2
	if est == 0 {
		return 1
	}
	return est
}
