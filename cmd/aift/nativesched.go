package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nativesched"
)

const nativeSchedulerRolesPath = "registry/native-scheduler/intelligence-roles.json"

const nativeSchedulerUsage = `Usage: aift native-scheduler <command>

Read-only commands (no lease required):
  validate [--file PATH]   Validate aift.schedule.v1 manifests (default: the
                           schedules in ` + nativeSchedulerRolesPath + `)
  roles [--file PATH]      Show the intelligence-role bindings and validate them
  status --dir DIR         Summarize an occurrence store and verify its journal

Registration, enabling, dispatch and acceptance are library operations that
require standing delegation and a Monolithic0de lease. They are not exposed
here until ULP-002 delegation is integrated.
`

type nativeSchedulerRoles struct {
	Schema    string                 `json:"schema"`
	Status    string                 `json:"status"`
	Roles     []map[string]any       `json:"roles"`
	Schedules []nativesched.Manifest `json:"schedules"`
}

func loadNativeSchedulerRoles(path string) (*nativeSchedulerRoles, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var roles nativeSchedulerRoles
	if err := json.Unmarshal(data, &roles); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if roles.Schema != "aift.native-scheduler.roles.v1" {
		return nil, fmt.Errorf("%s: schema must be aift.native-scheduler.roles.v1", path)
	}
	return &roles, nil
}

// loadManifestsForValidation accepts either a roles registry (its schedules
// are validated) or a plain manifest file (object or array).
func loadManifestsForValidation(path string) ([]nativesched.Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var probe struct {
		Schema    string          `json:"schema"`
		Schedules json.RawMessage `json:"schedules"`
	}
	if json.Unmarshal(data, &probe) == nil && probe.Schema == "aift.native-scheduler.roles.v1" {
		return nativesched.DecodeManifests(probe.Schedules)
	}
	return nativesched.DecodeManifests(data)
}

func validateManifestSet(ms []nativesched.Manifest) error {
	for _, m := range ms {
		if err := m.Validate(); err != nil {
			return err
		}
	}
	return nativesched.ValidateSet(ms)
}

func runNativeScheduler(args []string) error {
	if len(args) == 0 {
		fmt.Print(nativeSchedulerUsage)
		return fmt.Errorf("native-scheduler: missing command")
	}
	flags, _ := m0Flags(args[1:])
	switch args[0] {
	case "validate":
		path := flags["--file"]
		if path == "" {
			path = nativeSchedulerRolesPath
		}
		ms, err := loadManifestsForValidation(path)
		if err != nil {
			return fmt.Errorf("native-scheduler validate: %w", err)
		}
		if err := validateManifestSet(ms); err != nil {
			return fmt.Errorf("native-scheduler validate: %w", err)
		}
		ids := make([]string, 0, len(ms))
		for _, m := range ms {
			ids = append(ids, m.ID)
		}
		sort.Strings(ids)
		return printJSON(map[string]any{"file": path, "valid": true, "schedules": ids})
	case "roles":
		path := flags["--file"]
		if path == "" {
			path = nativeSchedulerRolesPath
		}
		roles, err := loadNativeSchedulerRoles(path)
		if err != nil {
			return fmt.Errorf("native-scheduler roles: %w", err)
		}
		if err := validateManifestSet(roles.Schedules); err != nil {
			return fmt.Errorf("native-scheduler roles: %w", err)
		}
		return printJSON(map[string]any{"status": roles.Status, "roles": roles.Roles, "schedulesValid": true})
	case "status":
		dir := flags["--dir"]
		if dir == "" {
			return fmt.Errorf("usage: aift native-scheduler status --dir DIR")
		}
		if _, err := os.Stat(filepath.Join(dir, "state.json")); errors.Is(err, os.ErrNotExist) {
			return printJSON(map[string]any{"dir": dir, "store": "absent"})
		}
		store, err := nativesched.Open(dir, nil)
		if err != nil {
			return fmt.Errorf("native-scheduler status: %w", err)
		}
		st, err := store.Read()
		if err != nil {
			return fmt.Errorf("native-scheduler status: %w", err)
		}
		byState := map[string]int{}
		for _, o := range st.Occurrences {
			byState[o.State]++
		}
		enabled := 0
		for _, s := range st.Schedules {
			if s.Enabled {
				enabled++
			}
		}
		journal := "verified"
		if err := store.VerifyJournal(); err != nil {
			journal = err.Error()
		}
		return printJSON(map[string]any{
			"dir":              dir,
			"store":            "present",
			"schedules":        len(st.Schedules),
			"enabledSchedules": enabled,
			"occurrences":      byState,
			"journalEntries":   len(st.Journal),
			"journal":          journal,
		})
	case "help", "--help", "-h":
		fmt.Print(nativeSchedulerUsage)
		return nil
	}
	fmt.Print(nativeSchedulerUsage)
	return fmt.Errorf("native-scheduler: unknown command %q", args[0])
}
