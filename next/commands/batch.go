package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/larksuite/cli/extension/command"
)

const (
	batchWorkers      = 4
	noChildExitCode   = -1
	confirmationExit  = 10
	batchChildEnvName = "FEISHU_NEXT_BATCH_CHILD"
)

var (
	batchConfirmation atomic.Bool
	stepIDPattern     = regexp.MustCompile(`^[\w-]+$`)
	stepReference     = regexp.MustCompile(`\{\{steps\.([\w-]+)\.data((?:\.[^.\s{}]+)*)\}\}`)
	stepIDAliases     = map[string][]string{
		"document_id":       {".document.document_id", ".doc_token", ".document_id"},
		"doc_token":         {".document.document_id", ".doc_token", ".document_id"},
		"revision_id":       {".document.revision_id"},
		"spreadsheet_token": {".spreadsheet.spreadsheet_token", ".token"},
		"sheet_id":          {".sheets.0.sheet_id", ".sheet.sheet_id"},
		"table_id":          {".table.id", ".table.table_id", ".default_table_id"},
		"base_token":        {".base.base_token", ".base.app_token", ".app.app_token"},
		"app_token":         {".base.base_token", ".base.app_token", ".app.app_token"},
		"field_id":          {".field.id", ".field.field_id"},
		"record_id":         {".record_id_list.0", ".record.record_id", ".record.id", ".records.0.record_id"},
		"chat_id":           {".chats.0.chat_id", ".items.0.chat_id"},
		"message_id":        {".messages.0.message_id", ".items.0.message_id", ".message.message_id"},
		"thread_id":         {".messages.0.thread_id", ".items.0.thread_id", ".message.thread_id"},
		"comment_id":        {".comment.comment_id"},
	}
)

type batchArgs struct {
	Plan        string `flag:"plan" schema:"required;minLength=1" doc:"JSON plan, @relative-file, or - for stdin"`
	StopOnError bool   `flag:"stop-on-error" schema:"optional;default=true" doc:"Skip dependent steps after a failed prerequisite"`
	prepared    batchPlan
}

type batchStep struct {
	ID        string   `json:"id"`
	Args      []string `json:"args"`
	DependsOn []string `json:"depends_on,omitempty"`
}

type batchPlan struct {
	Steps []batchStep `json:"steps"`
}

type stepResult struct {
	OK       bool `json:"ok"`
	ExitCode int  `json:"exit_code"`
	Data     any  `json:"data"`
	Error    any  `json:"error,omitempty"`

	confirmationStep string
}

type batchSummary struct {
	Total     int `json:"total"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
}

type batchResult struct {
	Steps   map[string]stepResult `json:"steps"`
	Summary batchSummary          `json:"summary"`

	confirmationRequired bool
}

type batchPreviewStep struct {
	batchStep
	Preview      any `json:"preview,omitempty"`
	PreviewError any `json:"preview_error,omitempty"`
}

type batchPreviewRequest struct {
	Method string         `json:"method"`
	URL    string         `json:"url"`
	Params map[string]any `json:"params"`
	Body   any            `json:"body"`
	Desc   string         `json:"desc"`
}

type stepFailure struct {
	Type       string `json:"type"`
	Message    string `json:"message"`
	Dependency string `json:"dependency,omitempty"`
}

func batchDefinition() command.Definition[batchArgs, batchResult] {
	return command.Definition[batchArgs, batchResult]{
		Metadata: metadata("+batch", "Run independent or dependent CLI commands from a JSON plan", command.RiskWrite),
		Input: command.InputDefinition{Fields: []command.InputField{{
			Name: "plan",
			CLI:  command.CLIInput{ValueSources: []command.ValueSource{command.SourceFlag, command.SourceFile, command.SourceStdin}},
		}}},
		Output: command.OutputDefinition{
			Mode: command.OutputFixedJSON, DisableHTMLEscaping: true,
			Data: command.DataDefinition{Shape: command.ObjectShape{Fields: []command.ValueField{
				{Name: "steps", Required: true, Description: "Step IDs mapped to ok, exit_code, data and any error",
					Shape: command.ObjectShape{AdditionalProperties: true, AdditionalPropertiesShape: command.ObjectShape{
						AdditionalProperties: true,
						Fields: []command.ValueField{
							{Name: "ok", Required: true, Shape: command.BooleanShape{}, Description: "Whether the step succeeded"},
							{Name: "exit_code", Required: true, Shape: command.IntegerShape{}, Description: "Child exit status or -1 if unavailable"},
						},
					}}},
				{Name: "summary", Required: true, Description: "Step counts", Shape: command.ObjectShape{Fields: []command.ValueField{
					{Name: "total", Required: true, Shape: command.IntegerShape{}, Description: "Number of planned steps"},
					{Name: "succeeded", Required: true, Shape: command.IntegerShape{}, Description: "Number of successful steps"},
					{Name: "failed", Required: true, Shape: command.IntegerShape{}, Description: "Number of failed or skipped steps"},
				}}},
			}}},
		},
		Hooks: command.Hooks[batchArgs, batchResult]{
			Normalize: prepareBatch,
			DryRun:    previewBatch,
			Execute:   executeBatch,
		},
	}
}

func prepareBatch(_ context.Context, _ command.CommandContext, args *batchArgs) error {
	if os.Getenv(batchChildEnvName) == "1" {
		return command.ValidationErrorf("nested +batch is not allowed").WithParam("--plan")
	}
	plan, err := parseBatchPlan(args.Plan)
	if err != nil {
		return command.ValidationErrorf("%v", err).WithParam("--plan").WithCause(err)
	}
	args.prepared = plan
	return nil
}

func previewBatch(ctx context.Context, _ command.CommandContext, args *batchArgs) *command.DryRun {
	executable, err := os.Executable()
	env := append(os.Environ(), batchChildEnvName+"=1", "LARKSUITE_CLI_NO_UPDATE_NOTIFIER=1")
	return buildBatchPreview(ctx, args, func(ctx context.Context, argv []string) stepResult {
		if err != nil {
			return stepResult{Error: stepFailure{Type: "execution", Message: err.Error()}}
		}
		return runChild(exec.CommandContext(ctx, executable, argv...), env)
	})
}

func buildBatchPreview(ctx context.Context, args *batchArgs, run func(context.Context, []string) stepResult) *command.DryRun {
	plan := struct {
		Steps       []batchPreviewStep `json:"steps"`
		StopOnError bool               `json:"stop_on_error"`
	}{Steps: make([]batchPreviewStep, 0, len(args.prepared.Steps)), StopOnError: args.StopOnError}
	var requests []command.Request
	for _, step := range args.prepared.Steps {
		planned := batchPreviewStep{batchStep: step}
		if !slices.ContainsFunc(step.Args, func(arg string) bool {
			return strings.Contains(arg, "{{steps.") || arg == "--dry-run" || strings.HasPrefix(arg, "--dry-run=")
		}) {
			index := 0
			if step.Args[0] == "next" {
				index = min(2, len(step.Args))
			}
			argv := slices.Insert(slices.Clone(step.Args), index, "--dry-run=true")
			child := run(ctx, argv)
			if child.OK {
				calls, complete := batchPreviewRequests(step.ID, child.Data)
				requests = append(requests, calls...)
				if !complete {
					planned.Preview = child.Data
				}
			} else {
				planned.PreviewError = child.Error
			}
		}
		plan.Steps = append(plan.Steps, planned)
	}
	description, _ := json.Marshal(plan)
	preview := command.NewDryRun().Desc(string(description))
	for _, request := range requests {
		preview.Add(request)
	}
	return preview
}

func batchPreviewRequests(stepID string, data any) ([]command.Request, bool) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, false
	}
	var preview struct {
		API []batchPreviewRequest `json:"api"`
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&preview); err != nil || len(preview.API) == 0 {
		return nil, false
	}
	constructors := map[string]func(string) command.Request{
		"GET": command.GET, "POST": command.POST, "PUT": command.PUT, "PATCH": command.PATCH, "DELETE": command.DELETE,
	}
	requests := make([]command.Request, 0, len(preview.API))
	for _, call := range preview.API {
		constructor, ok := constructors[call.Method]
		if !ok {
			continue
		}
		description := stepID
		if call.Desc != "" {
			description += ": " + call.Desc
		}
		request := constructor(call.URL).Params(call.Params).Body(call.Body).Desc(description)
		if command.ValidateRequestView(command.InspectRequest(request)) == nil {
			requests = append(requests, request)
		}
	}
	return requests, len(requests) == len(preview.API)
}

func BatchConfirmationPending() bool {
	return batchConfirmation.Load()
}

func ConsumeBatchExitCode() int {
	if batchConfirmation.Swap(false) {
		return confirmationExit
	}
	return 0
}

func executeBatch(ctx context.Context, _ command.CommandContext, args *batchArgs) (command.Result[batchResult], error) {
	executable, err := os.Executable()
	if err != nil {
		return command.Result[batchResult]{}, command.InternalErrorf("locate lark-cli executable: %v", err).WithCause(err)
	}
	env := append(os.Environ(), batchChildEnvName+"=1")
	result := runBatch(ctx, args.prepared, args.StopOnError, func(ctx context.Context, args []string) stepResult {
		return runChild(exec.CommandContext(ctx, executable, args...), env)
	})
	batchConfirmation.Store(result.confirmationRequired)
	return command.Success(result), nil
}

func decodeBatchJSON(raw string, dest any) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return fmt.Errorf("invalid batch plan: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("batch plan must contain exactly one JSON object or array")
	}
	return nil
}

func batchField(names string, fields ...json.RawMessage) (json.RawMessage, error) {
	var value json.RawMessage
	for _, field := range fields {
		if field != nil {
			if value != nil {
				return nil, fmt.Errorf("specify only one of %s", names)
			}
			value = field
		}
	}
	return value, nil
}

func splitBatchCommand(text string) ([]string, error) {
	var args []string
	var word strings.Builder
	var quote byte
	started := false
	for index := 0; index < len(text); index++ {
		ch := text[index]
		switch {
		case ch == '\\' && quote != '\'':
			if index+1 == len(text) {
				return nil, errors.New("trailing backslash in command")
			}
			next := text[index+1]
			if quote == '"' && !strings.ContainsRune("\"\\$`\n", rune(next)) {
				word.WriteByte(ch)
				continue
			}
			index++
			if next != '\n' {
				word.WriteByte(next)
				started = true
			}
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				word.WriteByte(ch)
			}
		case ch == '\'' || ch == '"':
			quote, started = ch, true
		case ch == ' ' || ch == '\t' || ch == '\n':
			if started {
				args = append(args, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteByte(ch)
			started = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote in command")
	}
	if started {
		args = append(args, word.String())
	}
	return args, nil
}

func decodeBatchSteps(raw string) ([]batchStep, error) {
	if !strings.HasPrefix(strings.TrimSpace(raw), "[") {
		var wrapper struct{ Steps, Tasks, Commands json.RawMessage }
		if err := decodeBatchJSON(raw, &wrapper); err != nil {
			return nil, err
		}
		array, err := batchField("steps, tasks, commands", wrapper.Steps, wrapper.Tasks, wrapper.Commands)
		if err != nil || array == nil {
			return nil, err
		}
		raw = string(array)
	}
	var input []struct {
		ID                 string
		DependsOn          []string `json:"depends_on"`
		Args, Cmd, Command json.RawMessage
	}
	if err := decodeBatchJSON(raw, &input); err != nil {
		return nil, err
	}
	steps := make([]batchStep, 0, len(input))
	for _, item := range input {
		step := batchStep{ID: item.ID, DependsOn: item.DependsOn}
		rawArgs, err := batchField("args, cmd, command", item.Args, item.Cmd, item.Command)
		if err == nil && len(rawArgs) != 0 {
			if rawArgs[0] == '"' {
				var text string
				if err = json.Unmarshal(rawArgs, &text); err == nil {
					step.Args, err = splitBatchCommand(text)
				}
			} else {
				err = json.Unmarshal(rawArgs, &step.Args)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", step.ID, err)
		}
		if len(step.Args) > 0 && step.Args[0] == "lark-cli" {
			step.Args = step.Args[1:]
		}
		steps = append(steps, step)
	}
	return steps, nil
}

func parseBatchPlan(raw string) (batchPlan, error) {
	steps, err := decodeBatchSteps(raw)
	if err != nil {
		return batchPlan{}, err
	}
	plan := batchPlan{Steps: steps}
	if len(plan.Steps) == 0 {
		return batchPlan{}, errors.New("batch plan requires at least one step")
	}
	ids := make(map[string]int, len(plan.Steps))
	for index, step := range plan.Steps {
		if !stepIDPattern.MatchString(step.ID) {
			return batchPlan{}, fmt.Errorf("step %d has invalid ID %q (use letters, digits, underscores or hyphens)", index+1, step.ID)
		}
		if _, exists := ids[step.ID]; exists {
			return batchPlan{}, fmt.Errorf("duplicate step ID %q", step.ID)
		}
		ids[step.ID] = index
		if len(step.Args) == 0 || strings.TrimSpace(step.Args[0]) == "" {
			return batchPlan{}, fmt.Errorf("step %q requires a command in args", step.ID)
		}
		if nestedBatch(step.Args) {
			return batchPlan{}, fmt.Errorf("step %q: nested +batch is not allowed", step.ID)
		}
	}
	for index := range plan.Steps {
		step := &plan.Steps[index]
		dependencies := make(map[string]bool)
		var resolved []string
		candidates := slices.Clone(step.DependsOn)
		for _, arg := range step.Args {
			for _, match := range stepReference.FindAllStringSubmatch(arg, -1) {
				candidates = append(candidates, match[1])
			}
			if strings.Contains(stepReference.ReplaceAllString(arg, ""), "{{steps.") {
				return batchPlan{}, fmt.Errorf("step %q has an invalid step reference", step.ID)
			}
		}
		for _, id := range candidates {
			if _, exists := ids[id]; !exists {
				return batchPlan{}, fmt.Errorf("step %q references unknown step %q", step.ID, id)
			}
			if !dependencies[id] {
				resolved = append(resolved, id)
				dependencies[id] = true
			}
		}
		step.DependsOn = resolved
	}
	dependents, pending, ready := batchGraph(plan)
	for index := 0; index < len(ready); index++ {
		for _, next := range dependents[ready[index]] {
			pending[next]--
			if pending[next] == 0 {
				ready = append(ready, next)
			}
		}
	}
	if len(ready) != len(plan.Steps) {
		return batchPlan{}, errors.New("batch plan contains a dependency cycle")
	}
	return plan, nil
}

func batchGraph(plan batchPlan) (map[string][]string, map[string]int, []string) {
	dependents := make(map[string][]string, len(plan.Steps))
	pending := make(map[string]int, len(plan.Steps))
	var ready []string
	for _, step := range plan.Steps {
		pending[step.ID] = len(step.DependsOn)
		if len(step.DependsOn) == 0 {
			ready = append(ready, step.ID)
		}
		for _, dependency := range step.DependsOn {
			dependents[dependency] = append(dependents[dependency], step.ID)
		}
	}
	return dependents, pending, ready
}

func nestedBatch(args []string) bool {
	for index, arg := range args {
		if arg == "next" || arg == string(MountDomain) {
			return slices.Contains(args[index+1:], "+batch")
		}
		if !strings.HasPrefix(arg, "-") && index == 0 {
			return false
		}
	}
	return false
}

type completedStep struct {
	id     string
	result stepResult
}

func runBatch(ctx context.Context, plan batchPlan, stopOnError bool, run func(context.Context, []string) stepResult) batchResult {
	result := batchResult{
		Steps:   make(map[string]stepResult, len(plan.Steps)),
		Summary: batchSummary{Total: len(plan.Steps)},
	}
	steps := make(map[string]batchStep, len(plan.Steps))
	for _, step := range plan.Steps {
		steps[step.ID] = step
	}
	dependents, pending, ready := batchGraph(plan)
	finished := make(chan completedStep, batchWorkers)
	active := 0
	record := func(id string, outcome stepResult) {
		if outcome.ExitCode == confirmationExit {
			outcome.confirmationStep = id
			result.confirmationRequired = true
		}
		result.Steps[id] = outcome
		if outcome.OK {
			result.Summary.Succeeded++
		} else {
			result.Summary.Failed++
		}
		for _, next := range dependents[id] {
			pending[next]--
			if pending[next] == 0 {
				ready = append(ready, next)
			}
		}
	}
	for len(ready) > 0 || active > 0 {
		for len(ready) > 0 && active < batchWorkers {
			id := ready[0]
			ready = ready[1:]
			step := steps[id]
			if blocked := blockedBy(step, result.Steps, stopOnError); blocked != nil {
				record(id, *blocked)
				continue
			}
			if err := ctx.Err(); err != nil {
				record(id, stepResult{ExitCode: noChildExitCode, Error: stepFailure{Type: "cancelled", Message: err.Error()}})
				continue
			}
			args, err := resolveStepArgs(step.Args, result.Steps)
			if err != nil {
				record(id, stepResult{ExitCode: noChildExitCode, Error: stepFailure{Type: "validation", Message: err.Error()}})
				continue
			}
			active++
			go func() {
				finished <- completedStep{id: id, result: run(ctx, args)}
			}()
		}
		if active > 0 {
			done := <-finished
			active--
			record(done.id, done.result)
		}
	}
	return result
}

func blockedBy(step batchStep, results map[string]stepResult, stopOnError bool) *stepResult {
	var failed string
	for _, id := range step.DependsOn {
		result := results[id]
		if result.confirmationStep != "" {
			return &stepResult{
				ExitCode: noChildExitCode,
				Error: stepFailure{
					Type: "confirmation_required", Message: "Prerequisite requires user confirmation", Dependency: result.confirmationStep,
				},
				confirmationStep: result.confirmationStep,
			}
		}
		if !result.OK && failed == "" {
			failed = id
		}
	}
	if stopOnError && failed != "" {
		return &stepResult{ExitCode: noChildExitCode, Error: stepFailure{
			Type: "dependency_failed", Message: "Prerequisite failed", Dependency: failed,
		}}
	}
	return nil
}

func resolveStepArgs(args []string, results map[string]stepResult) ([]string, error) {
	resolved := make([]string, len(args))
	for index, arg := range args {
		var resolveErr error
		resolved[index] = stepReference.ReplaceAllStringFunc(arg, func(reference string) string {
			match := stepReference.FindStringSubmatch(reference)
			data := results[match[1]].Data
			value, ok := resolveStepValue(data, match[2])
			if !ok {
				object, _ := data.(map[string]any)
				resolveErr = fmt.Errorf("cannot resolve %s (available top-level keys %q)", reference, slices.Sorted(maps.Keys(object)))
				return ""
			}
			if text, ok := value.(string); ok {
				return text
			}
			encoded, err := json.Marshal(value)
			if err != nil {
				resolveErr = fmt.Errorf("cannot encode %s: %w", reference, err)
			}
			return string(encoded)
		})
		if resolveErr != nil {
			return nil, resolveErr
		}
		if resolved[index] != arg {
			flag, _, _ := strings.Cut(resolved[index], "=")
			if flag == "--yes" || flag == "--confirm-send" {
				return nil, fmt.Errorf("%s must be written explicitly in the plan", flag)
			}
		}
	}
	if nestedBatch(resolved) {
		return nil, errors.New("nested +batch is not allowed")
	}
	if strings.TrimSpace(resolved[0]) == "" {
		return nil, errors.New("resolved args require a command")
	}
	return resolved, nil
}

func resolveStepValue(data any, path string) (any, bool) {
	if value, found := lookupStepValue(data, path); found {
		return value, true
	}
	for _, fallback := range stepIDAliases[strings.TrimPrefix(path, ".")] {
		if value, found := lookupStepValue(data, fallback); found && !emptyStepValue(value) {
			return value, true
		}
	}
	itemPath, isItem := strings.CutPrefix(path, ".items.")
	if !isItem || !strings.Contains(itemPath, ".") {
		return nil, false
	}
	object, _ := data.(map[string]any)
	if _, hasItems := object["items"]; hasItems {
		return nil, false
	}
	for _, key := range []string{"chats", "messages", "records"} {
		if list, ok := object[key].([]any); ok {
			if value, found := lookupStepValue(list, "."+itemPath); found {
				return value, true
			}
		}
	}
	return nil, false
}

func emptyStepValue(value any) bool {
	switch node := value.(type) {
	case nil:
		return true
	case string:
		return node == ""
	case []any:
		return len(node) == 0
	case map[string]any:
		return len(node) == 0
	default:
		return false
	}
}

func lookupStepValue(value any, path string) (any, bool) {
	if path == "" {
		return value, true
	}
	for _, part := range strings.Split(path[1:], ".") {
		switch node := value.(type) {
		case map[string]any:
			next, ok := node[part]
			if !ok {
				return nil, false
			}
			value = next
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(node) {
				return nil, false
			}
			value = node[index]
		default:
			return nil, false
		}
	}
	return value, true
}

func runChild(child *exec.Cmd, env []string) stepResult {
	var stdout, stderr bytes.Buffer
	child.Env = env
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	return parseStepOutput(stdout.Bytes(), stderr.Bytes(), err, childUsesJQ(child.Args[1:]))
}

func childUsesJQ(args []string) bool {
	var expression string
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			break
		}
		switch {
		case arg == "--jq" || arg == "-q":
			index++
			if index < len(args) {
				expression = args[index]
			}
		case strings.HasPrefix(arg, "--jq="):
			expression = strings.TrimPrefix(arg, "--jq=")
		case strings.HasPrefix(arg, "-q"):
			expression = strings.TrimPrefix(strings.TrimPrefix(arg, "-q"), "=")
		}
	}
	return expression != ""
}

func parseStepOutput(stdout, stderr []byte, err error, jq bool) stepResult {
	result := stepResult{OK: err == nil, Data: decodeChildOutput(stdout, jq)}
	if err != nil {
		result.ExitCode = noChildExitCode
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			result.ExitCode = exitErr.ExitCode()
		}
		result.Error = decodeChildOutput(stderr, false)
	}
	if envelope, ok := result.Data.(map[string]any); ok {
		data, hasData := envelope["data"]
		if success, hasStatus := envelope["ok"].(bool); hasStatus && (!jq || hasData || err != nil) {
			if hasData {
				result.Data = data
			}
			if !success {
				result.OK = false
				if result.Error == nil && result.ExitCode == confirmationExit {
					result.Error = envelope
				} else if result.Error == nil {
					result.Error = envelope["error"]
				}
			}
		}
	}
	if err != nil && result.Error == nil {
		if result.ExitCode == confirmationExit && result.Data != nil {
			result.Error = result.Data
		} else {
			result.Error = stepFailure{Type: "execution", Message: err.Error()}
		}
	}
	return result
}

func decodeChildOutput(output []byte, jq bool) any {
	if json.Valid(output) {
		decoder := json.NewDecoder(bytes.NewReader(output))
		decoder.UseNumber()
		var value any
		_ = decoder.Decode(&value)
		return value
	}
	if jq && len(output) > 0 {
		return strings.TrimSuffix(string(output), "\n")
	}
	if len(bytes.TrimSpace(output)) == 0 {
		return nil
	}
	return string(output)
}
