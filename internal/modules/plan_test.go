package modules

import (
	"reflect"
	"strings"
	"testing"
)

func TestPlanDependencies(t *testing.T) {
	a, b, c := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64)
	tests := []struct {
		name      string
		desired   map[string]ReleasePin
		installed map[string]string
		want      DependencyPlan
		err       string
	}{
		{"independent update", map[string]ReleasePin{"aetherion": {Digest: a}, "booksmith": {Digest: c, Requires: map[string]string{"aetherion": a}}}, map[string]string{"aetherion": a, "booksmith": b, "external": "unknown"}, DependencyPlan{[]string{"booksmith"}, []string{"aetherion"}, []string{"external"}}, ""},
		{"order", map[string]ReleasePin{"a": {Digest: a, Requires: map[string]string{"z": b}}, "z": {Digest: b}, "m": {Digest: c}}, nil, DependencyPlan{[]string{"z", "a", "m"}, []string{}, []string{}}, ""},
		{"missing", map[string]ReleasePin{"a": {Digest: a, Requires: map[string]string{"z": b}}}, nil, DependencyPlan{}, "missing dependency"},
		{"incompatible", map[string]ReleasePin{"a": {Digest: a, Requires: map[string]string{"z": b}}, "z": {Digest: c}}, nil, DependencyPlan{}, "incompatible dependency"},
		{"cycle", map[string]ReleasePin{"a": {Digest: a, Requires: map[string]string{"z": b}}, "z": {Digest: b, Requires: map[string]string{"a": a}}}, nil, DependencyPlan{}, "dependency cycle"},
		{"self cycle", map[string]ReleasePin{"a": {Digest: a, Requires: map[string]string{"a": a}}}, nil, DependencyPlan{}, "dependency cycle"},
		{"mutable", map[string]ReleasePin{"a": {Digest: "latest"}}, nil, DependencyPlan{}, "invalid release pin"},
		{"no removal", nil, map[string]string{"z": a, "a": b}, DependencyPlan{[]string{}, []string{}, []string{"a", "z"}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i := 0; i < 20; i++ {
				got, err := PlanDependencies(tt.desired, tt.installed)
				if tt.err != "" {
					if err == nil || !strings.Contains(err.Error(), tt.err) || !reflect.DeepEqual(got, DependencyPlan{}) {
						t.Fatalf("got %#v, %v", got, err)
					}
					continue
				}
				if err != nil || !reflect.DeepEqual(got, tt.want) {
					t.Fatalf("got %#v, %v; want %#v", got, err, tt.want)
				}
			}
		})
	}
}
