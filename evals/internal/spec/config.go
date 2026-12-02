package spec

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// MatrixConfig defines a full evaluation experiment across pluggable
// targets (CLI builds), harnesses, models, backends, and scenarios.
type MatrixConfig struct {
	Name       string            `yaml:"name" json:"name"`
	OutputDir  string            `yaml:"output_dir,omitempty" json:"output_dir,omitempty"`
	Trials     int               `yaml:"trials,omitempty" json:"trials,omitempty"`
	Alternate  bool              `yaml:"alternate_arm_order,omitempty" json:"alternate_arm_order,omitempty"`
	TimeoutSec int               `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
	Backend    BackendConfig     `yaml:"backend" json:"backend"`
	Targets    []TargetConfig    `yaml:"targets" json:"targets"`
	Harnesses  []HarnessConfig   `yaml:"harnesses" json:"harnesses"`
	Models     []ModelConfig     `yaml:"models" json:"models"`
	Scenarios  ScenarioSelection `yaml:"scenarios,omitempty" json:"scenarios,omitempty"`
}

// BackendConfig selects how Feishu API requests are served during evaluation.
type BackendConfig struct {
	// Type: "live" (real test Feishu org via proxy) or "replay" (recorded cassette).
	Type string `yaml:"type" json:"type"`
	// ConfigDir is the isolated LARKSUITE_CLI_CONFIG_DIR for live test org credentials.
	ConfigDir string `yaml:"config_dir,omitempty" json:"config_dir,omitempty"`
	// Profile selects a named lark-cli profile inside ConfigDir.
	Profile string `yaml:"profile,omitempty" json:"profile,omitempty"`
	// FixturesPath points to the JSON file produced by `feishu-eval seed-static`.
	FixturesPath string `yaml:"fixtures_path,omitempty" json:"fixtures_path,omitempty"`
	// CassetteDir is where live runs save redacted HTTP recordings or where replay reads them.
	CassetteDir string `yaml:"cassette_dir,omitempty" json:"cassette_dir,omitempty"`
	// RecordCassette saves redacted live HTTP interactions to CassetteDir when true.
	RecordCassette bool `yaml:"record_cassette,omitempty" json:"record_cassette,omitempty"`
	// BlockStaticMutations makes the local proxy reject writes/deletes targeting static fixtures.
	BlockStaticMutations bool `yaml:"block_static_mutations,omitempty" json:"block_static_mutations,omitempty"`
	// BlockExternalDeletes rejects DELETE calls unless explicitly allowed by the scenario.
	BlockExternalDeletes bool `yaml:"block_external_deletes,omitempty" json:"block_external_deletes,omitempty"`
	// SyntheticRTTMs injects fixed per-request latency in replay mode to simulate real network RTT.
	SyntheticRTTMs int `yaml:"synthetic_rtt_ms,omitempty" json:"synthetic_rtt_ms,omitempty"`
}

// TargetConfig describes one CLI build/configuration arm (e.g. "upstream" vs "next").
type TargetConfig struct {
	Name   string `yaml:"name" json:"name"`
	Binary string `yaml:"binary" json:"binary"`
	// Baseline marks this target as the reference arm in A/B comparison tables.
	Baseline bool `yaml:"baseline,omitempty" json:"baseline,omitempty"`
	// Env adds target-specific environment variables (e.g. kill-switch or feature flags).
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	// SkillsDir is a directory of Codex skills, relative to the evaluator's working directory or absolute.
	SkillsDir string `yaml:"skills_dir,omitempty" json:"skills_dir,omitempty"`
	// SystemPromptAppendix appends target-specific instructions (e.g. entry skill summary).
	SystemPromptAppendix string `yaml:"system_prompt_appendix,omitempty" json:"system_prompt_appendix,omitempty"`
}

// HarnessConfig selects how an LLM drives the CLI (built-in ReAct loop or external agent CLI).
type HarnessConfig struct {
	Name string `yaml:"name" json:"name"`
	// Type: "builtin-react", "claude-code", "codex", "opencode", or "exec".
	Type string `yaml:"type" json:"type"`
	// MaxTurns limits the number of model turns (for builtin-react and supported external harnesses).
	MaxTurns int `yaml:"max_turns,omitempty" json:"max_turns,omitempty"`
	// SystemPrompt overrides the default agent system prompt.
	SystemPrompt string `yaml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	// Command and Args are used by external adapters (claude-code/codex/opencode/exec).
	// Supported placeholders: {prompt}, {model}, {cwd}, {binary}, {system_prompt}.
	Command string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	// OutputParser selects how external CLI stdout is parsed: "auto", "claude-stream-json", "codex-json", "opencode-json", "json", "text".
	OutputParser string `yaml:"output_parser,omitempty" json:"output_parser,omitempty"`
}

// ModelConfig configures one LLM endpoint/tier.
type ModelConfig struct {
	Name string `yaml:"name" json:"name"`
	// Tier groups results in reports: "small" or "large" (or custom label).
	Tier string `yaml:"tier,omitempty" json:"tier,omitempty"`
	// Provider: "openai" (any OpenAI-compatible API), "anthropic", "gemini", "external" (handled by external harness), or "mock".
	Provider string `yaml:"provider" json:"provider"`
	// Model is the provider model ID (e.g. "gpt-4.1-mini", "claude-sonnet-4-20250514", "gemini-2.5-flash").
	Model           string `yaml:"model" json:"model"`
	ReasoningEffort string `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	// BaseURL overrides the default API base URL (e.g. OpenRouter, vLLM, LiteLLM).
	BaseURL string `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	// APIKeyEnv names the environment variable containing the API key.
	APIKeyEnv string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	// Temperature defaults to 0 for reproducibility unless explicitly set.
	Temperature *float64 `yaml:"temperature,omitempty" json:"temperature,omitempty"`
	// MaxOutputTokens caps per-turn generation.
	MaxOutputTokens int `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"`
	// ExtraHeaders adds provider-specific headers (e.g. OpenRouter HTTP-Referer).
	ExtraHeaders map[string]string `yaml:"extra_headers,omitempty" json:"extra_headers,omitempty"`
}

// ScenarioSelection filters built-in and custom YAML scenarios.
type ScenarioSelection struct {
	IDs          []string `yaml:"ids,omitempty" json:"ids,omitempty"`
	Suites       []string `yaml:"suites,omitempty" json:"suites,omitempty"`
	Domains      []string `yaml:"domains,omitempty" json:"domains,omitempty"`
	Tags         []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	CustomFiles  []string `yaml:"custom_files,omitempty" json:"custom_files,omitempty"`
	ExcludeIDs   []string `yaml:"exclude_ids,omitempty" json:"exclude_ids,omitempty"`
	AllowSkipped bool     `yaml:"allow_skipped,omitempty" json:"allow_skipped,omitempty"`
}

// LoadMatrixConfig reads, normalizes, and validates a YAML experiment matrix file.
func LoadMatrixConfig(path string) (*MatrixConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read matrix config %q: %w", path, err)
	}
	var cfg MatrixConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse matrix config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid matrix config %q: %w", path, err)
	}
	return &cfg, nil
}

// ApplyDefaults populates sensible defaults for omitted fields.
func (c *MatrixConfig) ApplyDefaults() {
	if c.Name == "" {
		c.Name = "feishu-cli-eval"
	}
	if c.OutputDir == "" {
		c.OutputDir = "reports"
	}
	if c.Trials <= 0 {
		c.Trials = 1
	}
	if c.TimeoutSec <= 0 {
		c.TimeoutSec = 180
	}
	if c.Backend.Type == "" {
		c.Backend.Type = "live"
	}
	for i := range c.Harnesses {
		if c.Harnesses[i].MaxTurns <= 0 {
			c.Harnesses[i].MaxTurns = 16
		}
		if c.Harnesses[i].Name == "" {
			c.Harnesses[i].Name = c.Harnesses[i].Type
		}
	}
	for i := range c.Models {
		if c.Models[i].Name == "" {
			c.Models[i].Name = c.Models[i].Model
		}
		if c.Models[i].Tier == "" {
			c.Models[i].Tier = "default"
		}
	}
}

// Validate checks structural invariants on the matrix configuration.
func (c *MatrixConfig) Validate() error {
	switch strings.ToLower(c.Backend.Type) {
	case "live", "replay":
	default:
		return fmt.Errorf("unsupported backend.type %q (want live or replay)", c.Backend.Type)
	}
	if len(c.Targets) == 0 {
		return fmt.Errorf("at least one target is required")
	}
	seenTargets := map[string]bool{}
	for _, t := range c.Targets {
		if t.Name == "" || t.Binary == "" {
			return fmt.Errorf("every target must declare name and binary")
		}
		if seenTargets[t.Name] {
			return fmt.Errorf("duplicate target name %q", t.Name)
		}
		seenTargets[t.Name] = true
	}
	if len(c.Harnesses) == 0 {
		return fmt.Errorf("at least one harness is required")
	}
	seenHarnesses := map[string]bool{}
	for _, h := range c.Harnesses {
		if h.Name == "" || h.Type == "" {
			return fmt.Errorf("every harness must declare name and type")
		}
		if seenHarnesses[h.Name] {
			return fmt.Errorf("duplicate harness name %q", h.Name)
		}
		seenHarnesses[h.Name] = true
	}
	if len(c.Models) == 0 {
		return fmt.Errorf("at least one model is required")
	}
	seenModels := map[string]bool{}
	for _, m := range c.Models {
		if m.Name == "" || m.Provider == "" || m.Model == "" {
			return fmt.Errorf("every model must declare name, provider, and model")
		}
		if seenModels[m.Name] {
			return fmt.Errorf("duplicate model name %q", m.Name)
		}
		seenModels[m.Name] = true
	}
	return nil
}
