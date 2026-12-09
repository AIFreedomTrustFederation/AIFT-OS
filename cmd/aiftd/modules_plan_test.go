package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModulesPlan(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "desired.json")
	i := filepath.Join(dir, "installed.json")
	digest := "sha256:" + strings.Repeat("a", 64)
	desired := `{"a":{"digest":"` + digest + `"}}`
	installed := `{"external":"opaque"}`
	for p, s := range map[string]string{d: desired, i: installed} {
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, stderr bytes.Buffer
	if err := runModulesPlan([]string{"--desired", d, "--installed", i}, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"external"`) || !strings.Contains(out.String(), `"a"`) {
		t.Fatal(out.String())
	}
	for p, s := range map[string]string{d: desired, i: installed} {
		got, err := os.ReadFile(p)
		if err != nil || string(got) != s {
			t.Fatalf("input changed: %s", p)
		}
	}
	for _, bad := range []string{`null`, `{"a":{},"a":{}}`, `{"a":{"digest":"x","requires":{"b":"x","b":"y"}}}`, `{"a":{"unexpected":true}}`, `{} {}`, `{"a":null}`, `{"a":{"digest":"` + digest + `","Digest":"` + digest + `"}}`, `{"a":{"DIGEST":"` + digest + `"}}`, `{"a":{"digest":"` + digest + `","requires":{},"Requires":{}}}`} {
		if err := os.WriteFile(d, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := runModulesPlan([]string{"--desired", d, "--installed", i}, &out, &stderr); err == nil || out.Len() != 0 {
			t.Fatalf("accepted invalid input: %s", bad)
		}
	}
}
