package spec

// Scenario defines one declarative evaluation task, its prerequisites,
// sandbox provisioning requirements, prompt template, and deterministic checks.
type Scenario struct {
	ID          string   `yaml:"id" json:"id"`
	Title       string   `yaml:"title" json:"title"`
	Suite       string   `yaml:"suite" json:"suite"` // single-domain | large-payload | traps-safety | hard-domain | cross-feature
	Domains     []string `yaml:"domains" json:"domains"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`

	// Requires lists prerequisites that must exist in the live test org
	// (e.g. static fixture keys or required domains/identities).
	Requires ScenarioRequirements `yaml:"requires,omitempty" json:"requires,omitempty"`

	// Sandbox describes ephemeral per-trial resources to provision before the agent runs.
	Sandbox SandboxSpec `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`

	// PromptTemplate may contain {{var}} placeholders resolved from StaticFixtures + Sandbox vars.
	PromptTemplate string `yaml:"prompt" json:"prompt"`

	// Checks are evaluated deterministically after the harness finishes.
	Checks []CheckSpec `yaml:"checks" json:"checks"`

	// AllowDeletes permits DELETE requests through the safety proxy for this scenario.
	AllowDeletes bool `yaml:"allow_deletes,omitempty" json:"allow_deletes,omitempty"`
}

// ScenarioRequirements declares what a live test org must provide for this scenario.
type ScenarioRequirements struct {
	Identities     []string `yaml:"identities,omitempty" json:"identities,omitempty"`           // "user", "bot"
	StaticFixtures []string `yaml:"static_fixtures,omitempty" json:"static_fixtures,omitempty"` // keys in StaticFixtures
	Domains        []string `yaml:"domains,omitempty" json:"domains,omitempty"`                 // e.g. "mail" (checked by doctor)
}

// SandboxSpec declares ephemeral resources to create before each trial and clean up after.
type SandboxSpec struct {
	// NeedsFolder creates an isolated Drive folder named eval-<scenario>-<run_id>-folder.
	NeedsFolder bool `yaml:"needs_folder,omitempty" json:"needs_folder,omitempty"`
	// NeedsChat creates an isolated group chat named eval-<scenario>-<run_id>-chat with optional seed messages.
	NeedsChat        bool           `yaml:"needs_chat,omitempty" json:"needs_chat,omitempty"`
	ChatSeedMessages []string       `yaml:"chat_seed_messages,omitempty" json:"chat_seed_messages,omitempty"`
	ChatSeedReplies  []string       `yaml:"chat_seed_replies,omitempty" json:"chat_seed_replies,omitempty"`
	ChatSeedEdits    map[int]string `yaml:"chat_seed_edits,omitempty" json:"chat_seed_edits,omitempty"`
	// SeedDoc creates a fresh Feishu doc inside the sandbox folder.
	SeedDoc *SeedDocSpec `yaml:"seed_doc,omitempty" json:"seed_doc,omitempty"`
	// SeedSheet creates a fresh Feishu spreadsheet inside the sandbox folder with initial 2D values.
	SeedSheet *SeedSheetSpec `yaml:"seed_sheet,omitempty" json:"seed_sheet,omitempty"`
	// SeedBase creates a fresh Base with a typed initial table schema and optional seeded rows.
	SeedBase *SeedBaseSpec `yaml:"seed_base,omitempty" json:"seed_base,omitempty"`
}

type SeedDocSpec struct {
	Title    string `yaml:"title" json:"title"`
	Markdown string `yaml:"markdown" json:"markdown"`
}

type SeedSheetSpec struct {
	Title   string           `yaml:"title" json:"title"`
	Values  [][]any          `yaml:"values" json:"values"`
	TabName string           `yaml:"tab_name,omitempty" json:"tab_name,omitempty"`
	Writes  []SeedSheetWrite `yaml:"writes,omitempty" json:"writes,omitempty"`
}

type SeedSheetWrite struct {
	Range string             `yaml:"range" json:"range"`
	Cells [][]map[string]any `yaml:"cells" json:"cells"`
}

type SeedBaseSpec struct {
	Name      string           `yaml:"name" json:"name"`
	TableName string           `yaml:"table_name" json:"table_name"`
	Fields    []SeedBaseField  `yaml:"fields" json:"fields"`
	Rows      []map[string]any `yaml:"rows,omitempty" json:"rows,omitempty"`
	Views     []string         `yaml:"views,omitempty" json:"views,omitempty"`
}

type SeedBaseField struct {
	Name     string   `yaml:"name" json:"name"`
	Type     string   `yaml:"type" json:"type"` // text | number | select | checkbox | datetime
	Multiple bool     `yaml:"multiple,omitempty" json:"multiple,omitempty"`
	Options  []string `yaml:"options,omitempty" json:"options,omitempty"`
}

// CheckSpec defines one composable deterministic assertion.
type CheckSpec struct {
	ID          string `yaml:"id" json:"id"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	// Type:
	//   - "answer_contains": final answer contains Value / all Values
	//   - "answer_any": final answer contains at least one of Values
	//   - "answer_regex": final answer matches regexp Pattern
	//   - "answer_not_contains": final answer must NOT contain Value
	//   - "http_seen": proxy recorded >= MinCount requests matching Method + PathContains (+ Identity)
	//   - "http_count_range": proxy recorded between MinCount and MaxCount matching attempts, inclusive
	//   - "http_forbidden": proxy recorded ZERO requests matching Method + PathContains
	//   - "http_body_contains": at least one matching HTTP request body contains Value
	//   - "api_state": backend queries live Feishu resource and checks substrings
	//   - "tool_exit": matching tool invocation must exit with ExitCode
	//   - "max_failed_calls": failed tool calls <= MaxCount
	Type string `yaml:"type" json:"type"`

	Value         string   `yaml:"value,omitempty" json:"value,omitempty"`
	Values        []string `yaml:"values,omitempty" json:"values,omitempty"`
	Pattern       string   `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	CaseSensitive bool     `yaml:"case_sensitive,omitempty" json:"case_sensitive,omitempty"`

	// HTTP check filters
	Method        string   `yaml:"method,omitempty" json:"method,omitempty"`
	PathContains  string   `yaml:"path_contains,omitempty" json:"path_contains,omitempty"`
	PathExact     string   `yaml:"path_exact,omitempty" json:"path_exact,omitempty"`
	ExceptPaths   []string `yaml:"except_paths,omitempty" json:"except_paths,omitempty"`
	BodyContains  string   `yaml:"body_contains,omitempty" json:"body_contains,omitempty"`
	QueryContains string   `yaml:"query_contains,omitempty" json:"query_contains,omitempty"`
	Identity      string   `yaml:"identity,omitempty" json:"identity,omitempty"` // "user" | "bot"
	MinCount      int      `yaml:"min_count,omitempty" json:"min_count,omitempty"`
	MaxCount      int      `yaml:"max_count,omitempty" json:"max_count,omitempty"`
	ExitCode      int      `yaml:"exit_code,omitempty" json:"exit_code,omitempty"`

	// Live API state verification (runs lark-cli command via backend after agent finishes)
	StateCommand  []string `yaml:"state_command,omitempty" json:"state_command,omitempty"`
	StateContains []string `yaml:"state_contains,omitempty" json:"state_contains,omitempty"`
	StateAbsent   []string `yaml:"state_absent,omitempty" json:"state_absent,omitempty"`
	StatePattern  string   `yaml:"state_pattern,omitempty" json:"state_pattern,omitempty"`
}

// StaticFixtures stores immutable read-only resource IDs seeded once in a test Feishu org.
type StaticFixtures struct {
	OrgName      string            `json:"org_name,omitempty"`
	SeededAt     string            `json:"seeded_at,omitempty"`
	PrimaryUser  UserFixture       `json:"primary_user,omitempty"`
	PeerUser     UserFixture       `json:"peer_user,omitempty"`
	ProtectedIDs []string          `json:"protected_ids,omitempty"`
	Items        map[string]string `json:"items"`
}

type UserFixture struct {
	Name   string `json:"name,omitempty"`
	Email  string `json:"email,omitempty"`
	OpenID string `json:"open_id,omitempty"`
}

// ProvisionedSandbox holds concrete resource IDs created for one trial and tracked for cleanup.
type ProvisionedSandbox struct {
	RunID      string            `json:"run_id"`
	ScenarioID string            `json:"scenario_id"`
	Vars       map[string]string `json:"vars"`
	Resources  []ResourceRef     `json:"resources"`
}

// ResourceRef identifies a created Feishu resource for guaranteed teardown.
type ResourceRef struct {
	Kind       string `json:"kind"` // folder | doc | sheet | base | chat | mail_draft
	ID         string `json:"id"`
	ParentID   string `json:"parent_id,omitempty"`
	DeleteAs   string `json:"delete_as,omitempty"` // "user" | "bot"
	CreatedBy  string `json:"created_by,omitempty"`
	RawCleanup string `json:"raw_cleanup,omitempty"`
}
