package modules

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ReleasePin is publisher-controlled desired state, not generated discovery metadata.
type ReleasePin struct {
	Digest   string            `json:"digest"`
	Requires map[string]string `json:"requires,omitempty"`
}

// DependencyPlan contains only names; it never authorizes execution or removal.
type DependencyPlan struct {
	Stage     []string `json:"stage"`
	Unchanged []string `json:"unchanged"`
	Unmanaged []string `json:"unmanaged"`
}

var immutableDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// PlanDependencies validates exact dependency pins and returns deterministic staging order.
// Installed entries outside desired state remain untouched, even if their digest is unknown.
func PlanDependencies(desired map[string]ReleasePin, installed map[string]string) (DependencyPlan, error) {
	result := DependencyPlan{Stage: []string{}, Unchanged: []string{}, Unmanaged: []string{}}
	state := map[string]uint8{}
	var visit func(string) error
	visit = func(name string) error {
		if state[name] == 1 {
			return fmt.Errorf("dependency cycle: %s", name)
		}
		if state[name] == 2 {
			return nil
		}
		pin, ok := desired[name]
		if !ok {
			return fmt.Errorf("missing dependency: %s", name)
		}
		if strings.TrimSpace(name) == "" || !immutableDigest.MatchString(pin.Digest) {
			return fmt.Errorf("invalid release pin: %q", name)
		}
		state[name] = 1
		for _, dep := range sortedKeys(pin.Requires) {
			if err := visit(dep); err != nil {
				return err
			}
			if desired[dep].Digest != pin.Requires[dep] {
				return fmt.Errorf("incompatible dependency: %s requires %s", name, dep)
			}
		}
		state[name] = 2
		if installed[name] == pin.Digest {
			result.Unchanged = append(result.Unchanged, name)
		} else {
			result.Stage = append(result.Stage, name)
		}
		return nil
	}
	for _, name := range sortedKeys(desired) {
		if err := visit(name); err != nil {
			return DependencyPlan{}, err
		}
	}
	for _, name := range sortedKeys(installed) {
		if _, ok := desired[name]; !ok {
			result.Unmanaged = append(result.Unmanaged, name)
		}
	}
	return result, nil
}
