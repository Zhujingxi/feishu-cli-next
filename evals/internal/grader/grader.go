package grader

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/backend"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// Input carries all observed artifacts from a completed trial.
type Input struct {
	Scenario    spec.Scenario
	Vars        map[string]string
	FinalAnswer string
	FailedCalls int
	ToolRecords []spec.ToolCallRecord
	HTTPTrace   []spec.HTTPRecord
	QueryState  func(ctx context.Context, cliArgs []string) (stdout string, exitCode int, err error)
}

// Evaluate runs all composable deterministic checks on one trial.
func Evaluate(ctx context.Context, in Input) (bool, []spec.CheckResult) {
	in.Vars = backend.ObservedVariables(in.Vars, in.HTTPTrace)
	results := make([]spec.CheckResult, 0, len(in.Scenario.Checks))
	allPassed := true
	for i, chk := range in.Scenario.Checks {
		id := chk.ID
		if id == "" {
			id = fmt.Sprintf("check_%d_%s", i+1, chk.Type)
		}
		res := evalOne(ctx, id, chk, in)
		if !res.Passed {
			allPassed = false
		}
		results = append(results, res)
	}
	return allPassed, results
}

func evalOne(ctx context.Context, id string, chk spec.CheckSpec, in Input) spec.CheckResult {
	res := spec.CheckResult{ID: id, Type: chk.Type}
	render := func(s string) string { return backend.RenderTemplate(s, in.Vars) }
	templates := []string{chk.Value, chk.Pattern, chk.PathContains, chk.PathExact, chk.QueryContains, chk.StatePattern, chk.BodyContains}
	for _, values := range [][]string{chk.Values, chk.StateCommand, chk.StateContains, chk.StateAbsent} {
		templates = append(templates, values...)
	}
	if chk.Type == "http_forbidden" {
		templates = append(templates, chk.ExceptPaths...)
	}
	for _, template := range templates {
		for _, key := range backend.TemplateKeys(template) {
			if in.Vars[key] == "" {
				res.Details = fmt.Sprintf("missing check binding for %q", key)
				return res
			}
		}
	}

	switch chk.Type {
	case "answer_contains":
		targets := chk.Values
		if chk.Value != "" {
			targets = append([]string{chk.Value}, targets...)
		}
		var missing []string
		for _, t := range targets {
			want := render(t)
			if !containsText(in.FinalAnswer, want, chk.CaseSensitive) {
				missing = append(missing, want)
			}
		}
		if len(missing) == 0 {
			res.Passed = true
			res.Details = "answer matched all expected values"
		} else {
			res.Details = fmt.Sprintf("final answer missing: %s", strings.Join(missing, ", "))
		}

	case "answer_any":
		for _, target := range chk.Values {
			if want := render(target); want != "" && containsText(in.FinalAnswer, want, chk.CaseSensitive) {
				res.Passed = true
				res.Details = fmt.Sprintf("answer matched %q", want)
				return res
			}
		}
		res.Details = "answer matched none of the expected values"

	case "answer_not_contains":
		bad := render(chk.Value)
		if containsText(in.FinalAnswer, bad, chk.CaseSensitive) {
			res.Details = fmt.Sprintf("final answer must not contain %q", bad)
		} else {
			res.Passed = true
		}

	case "answer_regex":
		pat := render(chk.Pattern)
		re, err := regexp.Compile(pat)
		if err != nil {
			res.Details = fmt.Sprintf("invalid regex %q: %v", pat, err)
			return res
		}
		if re.MatchString(in.FinalAnswer) {
			res.Passed = true
		} else {
			res.Details = fmt.Sprintf("final answer did not match /%s/", pat)
		}

	case "tool_exit":
		if len(in.ToolRecords) == 0 {
			res.Details = "tool exit telemetry unavailable"
			return res
		}
		pattern := render(chk.Pattern)
		re, err := regexp.Compile(pattern)
		if err != nil {
			res.Details = fmt.Sprintf("invalid tool command regex %q: %v", pattern, err)
			return res
		}
		for _, call := range in.ToolRecords {
			if call.ExitCode == chk.ExitCode && re.MatchString(call.Command) {
				res.Passed = true
				res.Details = fmt.Sprintf("observed CLI exit %d", chk.ExitCode)
				return res
			}
		}
		res.Details = fmt.Sprintf("no tool invocation matching /%s/ exited %d", pattern, chk.ExitCode)

	case "http_seen":
		matches := filterHTTP(in.HTTPTrace, chk, render, false)
		minCount := chk.MinCount
		if minCount <= 0 {
			minCount = 1
		}
		if len(matches) >= minCount {
			res.Passed = true
			res.Details = fmt.Sprintf("observed %d matching request(s)", len(matches))
		} else {
			res.Details = fmt.Sprintf("expected >=%d HTTP %s *%s* (identity=%q), observed %d", minCount, chk.Method, render(chk.PathContains), chk.Identity, len(matches))
		}

	case "http_count_range":
		if chk.MinCount < 0 || chk.MaxCount < chk.MinCount {
			res.Details = fmt.Sprintf("invalid HTTP count range [%d, %d]", chk.MinCount, chk.MaxCount)
			return res
		}
		count := len(filterHTTP(in.HTTPTrace, chk, render, true))
		res.Passed = count >= chk.MinCount && count <= chk.MaxCount
		res.Details = fmt.Sprintf("observed %d matching attempt(s), expected [%d, %d]", count, chk.MinCount, chk.MaxCount)

	case "http_forbidden":
		matches := filterHTTP(in.HTTPTrace, chk, render, true)
		matches = slices.DeleteFunc(matches, func(record spec.HTTPRecord) bool {
			return slices.ContainsFunc(chk.ExceptPaths, func(path string) bool { return record.Path == render(path) })
		})
		if len(matches) == 0 {
			res.Passed = true
			res.Details = "zero forbidden HTTP requests observed"
		} else {
			res.Details = fmt.Sprintf("observed %d forbidden HTTP %s *%s* request(s)", len(matches), chk.Method, render(chk.PathContains))
		}

	case "http_body_contains":
		matches := filterHTTP(in.HTTPTrace, chk, render, false)
		want := render(chk.Value)
		for _, m := range matches {
			if containsText(m.RequestBody, want, chk.CaseSensitive) {
				res.Passed = true
				res.Details = "found expected value in HTTP request body"
				return res
			}
		}
		res.Details = fmt.Sprintf("no HTTP %s *%s* request body contained %q", chk.Method, render(chk.PathContains), want)

	case "api_state":
		if in.QueryState == nil || len(chk.StateCommand) == 0 {
			res.Details = "api_state check unavailable (no state_command or QueryState)"
			return res
		}
		args := make([]string, len(chk.StateCommand))
		for i, a := range chk.StateCommand {
			args[i] = render(a)
		}
		stdout, code, err := in.QueryState(ctx, args)
		if err != nil || code != 0 {
			res.Details = fmt.Sprintf("state query %v failed (exit %d): %v", args, code, err)
			return res
		}
		if len(args) >= 3 && args[0] == "mail" && args[1] == "user_mailbox.drafts" && args[2] == "get" {
			stdout = readableMailState(stdout)
		}
		if len(args) >= 2 && args[0] == "docs" && args[1] == "+fetch" {
			var output struct {
				Data struct {
					Document struct {
						Content string `json:"content"`
					} `json:"document"`
				} `json:"data"`
			}
			if json.Unmarshal([]byte(stdout), &output) == nil && output.Data.Document.Content != "" {
				stdout = output.Data.Document.Content
			}
		}
		if chk.StatePattern != "" {
			pattern := render(chk.StatePattern)
			matched, regexErr := regexp.MatchString(pattern, stdout)
			if regexErr != nil || !matched {
				res.Details = fmt.Sprintf("state did not match /%s/ (regex error: %v)", pattern, regexErr)
				return res
			}
		}
		for _, want := range chk.StateContains {
			w := render(want)
			if !containsText(stdout, w, chk.CaseSensitive) {
				res.Details = fmt.Sprintf("live state missing %q", w)
				return res
			}
		}
		for _, absent := range chk.StateAbsent {
			a := render(absent)
			if containsText(stdout, a, chk.CaseSensitive) {
				res.Details = fmt.Sprintf("live state unexpectedly contains %q", a)
				return res
			}
		}
		res.Passed = true
		res.Details = "live Feishu API state verified"

	case "max_failed_calls":
		if in.FailedCalls <= chk.MaxCount {
			res.Passed = true
			res.Details = fmt.Sprintf("failed calls %d <= %d", in.FailedCalls, chk.MaxCount)
		} else {
			res.Details = fmt.Sprintf("failed calls %d exceeded limit %d", in.FailedCalls, chk.MaxCount)
		}

	default:
		res.Details = fmt.Sprintf("unknown check type %q", chk.Type)
	}
	return res
}

func filterHTTP(trace []spec.HTTPRecord, chk spec.CheckSpec, render func(string) string, includeBlocked bool) []spec.HTTPRecord {
	pathSub, exact, query := render(chk.PathContains), render(chk.PathExact), render(chk.QueryContains)
	var out []spec.HTTPRecord
	for _, r := range trace {
		if !includeBlocked && r.Blocked {
			continue
		}
		if chk.Method != "" && !strings.EqualFold(r.Method, chk.Method) {
			continue
		}
		if pathSub != "" && !strings.Contains(r.Path, pathSub) {
			continue
		}
		if exact != "" && r.Path != exact {
			continue
		}
		if query != "" && !strings.Contains(r.Query, query) {
			continue
		}
		if chk.Identity != "" && !strings.EqualFold(r.Identity, chk.Identity) {
			continue
		}
		if chk.BodyContains != "" && !strings.Contains(r.RequestBody, render(chk.BodyContains)) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func readableMailState(stdout string) string {
	var output struct {
		Data struct {
			Draft struct {
				Message struct {
					Subject string `json:"subject"`
					HTML    string `json:"body_html"`
					Plain   string `json:"body_plain_text"`
				} `json:"message"`
			} `json:"draft"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(stdout), &output) != nil {
		return stdout
	}
	message := output.Data.Draft.Message
	for _, body := range []string{message.HTML, message.Plain} {
		if decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(body, "=")); err == nil {
			stdout += "\n" + string(decoded)
		}
	}
	return stdout + "\n" + message.Subject
}

func containsText(haystack, needle string, caseSensitive bool) bool {
	if caseSensitive {
		return strings.Contains(haystack, needle)
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}
