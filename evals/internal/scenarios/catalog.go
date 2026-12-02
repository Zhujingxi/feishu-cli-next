package scenarios

import (
	"fmt"
	"os"
	"strings"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
	"gopkg.in/yaml.v3"
)

// Select returns built-in + custom YAML scenarios matching sel.
func Select(sel spec.ScenarioSelection) ([]spec.Scenario, error) {
	all := Core5()
	wantIDs := toSet(sel.IDs)
	wantSuites := toSet(sel.Suites)
	for _, task := range Extreme() {
		shortID, _, _ := strings.Cut(strings.ToLower(task.ID), "_")
		if wantIDs[shortID] {
			wantIDs[strings.ToLower(task.ID)] = true
		}
		if wantSuites["all"] || wantSuites["extreme"] || wantIDs[strings.ToLower(task.ID)] {
			all = append(all, task)
		}
	}
	for _, f := range sel.CustomFiles {
		custom, err := LoadYAMLFile(f)
		if err != nil {
			return nil, err
		}
		all = append(all, custom...)
	}

	exclude := toSet(sel.ExcludeIDs)
	wantDomains := toSet(sel.Domains)
	wantTags := toSet(sel.Tags)

	var out []spec.Scenario
	for _, sc := range all {
		if exclude[strings.ToLower(sc.ID)] {
			continue
		}
		if len(wantIDs) > 0 && !wantIDs[strings.ToLower(sc.ID)] {
			continue
		}
		if len(wantSuites) > 0 && !wantSuites["all"] && !wantSuites[strings.ToLower(sc.Suite)] {
			continue
		}
		if len(wantDomains) > 0 && !anyMatch(sc.Domains, wantDomains) {
			continue
		}
		if len(wantTags) > 0 && !anyMatch(sc.Tags, wantTags) {
			continue
		}
		out = append(out, sc)
	}
	return out, nil
}

// LoadYAMLFile loads either a single Scenario or a list of Scenarios from a YAML file.
func LoadYAMLFile(path string) ([]spec.Scenario, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read custom scenarios %q: %w", path, err)
	}
	var list []spec.Scenario
	if err := yaml.Unmarshal(raw, &list); err == nil && len(list) > 0 && list[0].ID != "" {
		return list, nil
	}
	var wrapper struct {
		Scenarios []spec.Scenario `yaml:"scenarios"`
	}
	if err := yaml.Unmarshal(raw, &wrapper); err == nil && len(wrapper.Scenarios) > 0 {
		return wrapper.Scenarios, nil
	}
	var single spec.Scenario
	if err := yaml.Unmarshal(raw, &single); err == nil && single.ID != "" {
		return []spec.Scenario{single}, nil
	}
	return nil, fmt.Errorf("could not parse scenarios from %q", path)
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[strings.ToLower(strings.TrimSpace(s))] = true
	}
	return m
}

func anyMatch(values []string, set map[string]bool) bool {
	for _, v := range values {
		if set[strings.ToLower(strings.TrimSpace(v))] {
			return true
		}
	}
	return false
}
