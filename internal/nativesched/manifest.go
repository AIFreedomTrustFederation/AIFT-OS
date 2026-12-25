// Package nativesched is the native Federation scheduler increment that sits on
// top of the existing native foundation: Monolithic0de (ULP-001 fenced leases),
// the Nervous System outbox, and the native Compose lifecycle. It does not add
// a second lease authority, identity issuer, module registry or event bus.
//
// This file validates aift.schedule.v1 manifests (the proposed contract in
// docs/architecture/native-federation-scheduler, AIFT-OS PR #249) strictly and
// fails closed: unknown fields, unsupported semantics, out-of-range limits,
// unknown time zones, undeclared dependencies and dependency cycles are errors.
package nativesched

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"time"
	_ "time/tzdata" // pin IANA zone data into the binary: no host tzdata dependency
)

// ManifestSchema is the only accepted manifest schema identifier.
const ManifestSchema = "aift.schedule.v1"

// MaxLeaseSeconds is the mandatory ten-minute ceiling on any mutation lease.
// It equals monolithic0de.StandardLease and is enforced again at acquisition.
const MaxLeaseSeconds = 600

var (
	ErrInvalidManifest = errors.New("nativesched: invalid manifest")
	identRE            = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[._-][a-z0-9]+)*$`)
	localTimeRE        = regexp.MustCompile(`^(?:[01][0-9]|2[0-3]):[0-5][0-9]$`)
	acceptanceRE       = regexp.MustCompile(`^A[0-9]{2}$`)
)

// Manifest mirrors aift.schedule.v1. Field order is the canonical digest order.
type Manifest struct {
	ID              string    `json:"id"`
	Label           string    `json:"label"`
	Schema          string    `json:"schema"`
	Revision        int64     `json:"revision"`
	Enabled         bool      `json:"enabled"`
	OwnerModule     string    `json:"ownerModule"`
	Scope           string    `json:"scope"`
	Risk            string    `json:"risk"`
	Handler         string    `json:"handler"`
	Trigger         Trigger   `json:"trigger"`
	Capabilities    []string  `json:"capabilities"`
	DependsOn       []string  `json:"dependsOn"`
	Execution       Execution `json:"execution"`
	Recovery        Recovery  `json:"recovery"`
	ReceiptRequired bool      `json:"receiptRequired"`
	AcceptanceIDs   []string  `json:"acceptanceIds"`
}

// Trigger is one of interval, calendar, event, dependency or manual. Fields that
// do not belong to the declared type must be empty (enforced in Validate).
type Trigger struct {
	Type       string `json:"type"`
	Seconds    int64  `json:"seconds,omitempty"`
	Timezone   string `json:"timezone,omitempty"`
	LocalTime  string `json:"localTime,omitempty"`
	DaysOfWeek []int  `json:"daysOfWeek,omitempty"`
	GapPolicy  string `json:"gapPolicy,omitempty"`
	FoldPolicy string `json:"foldPolicy,omitempty"`
	Topic      string `json:"topic,omitempty"`
	EventKind  string `json:"eventKind,omitempty"`
	ScheduleID string `json:"scheduleId,omitempty"`
}

type Execution struct {
	Provider        string    `json:"provider"`
	TimeoutSeconds  int64     `json:"timeoutSeconds"`
	LeaseSecondsMax int64     `json:"leaseSecondsMax"`
	MaxConcurrent   int       `json:"maxConcurrent"`
	Resources       Resources `json:"resources"`
}

type Resources struct {
	CPUMillis     int64  `json:"cpuMillis"`
	MemoryMiB     int64  `json:"memoryMiB"`
	DiskMiB       int64  `json:"diskMiB"`
	OutputKiB     int64  `json:"outputKiB"`
	NetworkPolicy string `json:"networkPolicy"`
}

type Recovery struct {
	MissedRuns  string `json:"missedRuns"`
	MaxCatchUp  int    `json:"maxCatchUp"`
	MaxAttempts int    `json:"maxAttempts"`
}

// DecodeManifests strictly decodes either one manifest object or an array.
// Unknown fields fail closed.
func DecodeManifests(data []byte) ([]Manifest, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: empty document", ErrInvalidManifest)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var out []Manifest
	if trimmed[0] == '[' {
		if err := dec.Decode(&out); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
		}
	} else {
		var m Manifest
		if err := dec.Decode(&m); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
		}
		out = []Manifest{m}
	}
	if dec.More() {
		return nil, fmt.Errorf("%w: trailing data", ErrInvalidManifest)
	}
	return out, nil
}

func bad(id, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", ErrInvalidManifest, id, fmt.Sprintf(format, args...))
}

func inRange(v, lo, hi int64) bool { return v >= lo && v <= hi }

func uniqueIdents(id, field string, items []string, min, max int, re *regexp.Regexp) error {
	if len(items) < min || len(items) > max {
		return bad(id, "%s must have %d..%d items", field, min, max)
	}
	seen := map[string]bool{}
	for _, it := range items {
		if len(it) > 128 || !re.MatchString(it) {
			return bad(id, "%s item %q is invalid", field, it)
		}
		if seen[it] {
			return bad(id, "%s item %q is duplicated", field, it)
		}
		seen[it] = true
	}
	return nil
}

// Validate checks one manifest against aift.schedule.v1, including the schema's
// conditional rules and the semantic rules the schema cannot express.
func (m Manifest) Validate() error {
	id := m.ID
	if len(id) > 128 || !identRE.MatchString(id) {
		return bad(fmt.Sprintf("%q", id), "id is invalid")
	}
	if l := len([]rune(m.Label)); l < 1 || l > 80 {
		return bad(id, "label must be 1..80 characters")
	}
	if m.Schema != ManifestSchema {
		return bad(id, "schema must be %s", ManifestSchema)
	}
	if !inRange(m.Revision, 1, 2147483647) {
		return bad(id, "revision out of range")
	}
	if len(m.OwnerModule) > 128 || !identRE.MatchString(m.OwnerModule) {
		return bad(id, "ownerModule is invalid")
	}
	switch m.Scope {
	case "node", "module", "federation", "cognitive", "continuity":
	default:
		return bad(id, "scope %q is not supported", m.Scope)
	}
	switch m.Risk {
	case "read_only", "controlled_write", "release":
	default:
		return bad(id, "risk %q is not supported", m.Risk)
	}
	if len(m.Handler) > 128 || !identRE.MatchString(m.Handler) {
		return bad(id, "handler is invalid")
	}
	if err := m.Trigger.validate(id); err != nil {
		return err
	}
	if err := uniqueIdents(id, "capabilities", m.Capabilities, 1, 32, identRE); err != nil {
		return err
	}
	if m.DependsOn == nil {
		return bad(id, "dependsOn is required (may be empty)")
	}
	if err := uniqueIdents(id, "dependsOn", m.DependsOn, 0, 64, identRE); err != nil {
		return err
	}
	for _, d := range m.DependsOn {
		if d == m.ID {
			return bad(id, "a schedule cannot depend on itself")
		}
	}
	e := m.Execution
	if e.Provider != "native" {
		return bad(id, "execution.provider must be native")
	}
	if !inRange(e.TimeoutSeconds, 1, 3600) {
		return bad(id, "execution.timeoutSeconds out of range")
	}
	if !inRange(e.LeaseSecondsMax, 1, MaxLeaseSeconds) {
		return bad(id, "execution.leaseSecondsMax must be 1..%d", MaxLeaseSeconds)
	}
	if !inRange(int64(e.MaxConcurrent), 1, 16) {
		return bad(id, "execution.maxConcurrent out of range")
	}
	r := e.Resources
	if !inRange(r.CPUMillis, 1, 64000) || !inRange(r.MemoryMiB, 32, 131072) ||
		!inRange(r.DiskMiB, 16, 1048576) || !inRange(r.OutputKiB, 1, 65536) {
		return bad(id, "execution.resources out of range")
	}
	if r.NetworkPolicy != "deny_by_default" && r.NetworkPolicy != "allowlisted" {
		return bad(id, "execution.resources.networkPolicy is not supported")
	}
	if m.Risk != "read_only" && e.MaxConcurrent != 1 {
		return bad(id, "write and release schedules must have maxConcurrent 1")
	}
	rc := m.Recovery
	if !inRange(int64(rc.MaxCatchUp), 0, 100) || !inRange(int64(rc.MaxAttempts), 1, 10) {
		return bad(id, "recovery limits out of range")
	}
	switch rc.MissedRuns {
	case "skip":
		if rc.MaxCatchUp != 0 {
			return bad(id, "missedRuns skip requires maxCatchUp 0")
		}
	case "coalesce":
		if rc.MaxCatchUp != 1 {
			return bad(id, "missedRuns coalesce requires maxCatchUp 1")
		}
	case "bounded_catch_up":
		if rc.MaxCatchUp < 1 {
			return bad(id, "missedRuns bounded_catch_up requires maxCatchUp >= 1")
		}
	default:
		return bad(id, "recovery.missedRuns %q is not supported", rc.MissedRuns)
	}
	if !m.ReceiptRequired {
		return bad(id, "receiptRequired must be true")
	}
	return uniqueIdents(id, "acceptanceIds", m.AcceptanceIDs, 1, 25, acceptanceRE)
}

func (t Trigger) validate(id string) error {
	emptyExcept := func(allowed ...string) error {
		set := map[string]bool{}
		for _, a := range allowed {
			set[a] = true
		}
		fields := map[string]bool{
			"seconds":    t.Seconds != 0,
			"timezone":   t.Timezone != "",
			"localTime":  t.LocalTime != "",
			"daysOfWeek": t.DaysOfWeek != nil,
			"gapPolicy":  t.GapPolicy != "",
			"foldPolicy": t.FoldPolicy != "",
			"topic":      t.Topic != "",
			"eventKind":  t.EventKind != "",
			"scheduleId": t.ScheduleID != "",
		}
		for name, present := range fields {
			if present && !set[name] {
				return bad(id, "trigger field %s is not allowed for type %s", name, t.Type)
			}
		}
		return nil
	}
	switch t.Type {
	case "interval":
		if !inRange(t.Seconds, 60, 2678400) {
			return bad(id, "interval seconds must be 60..2678400")
		}
		return emptyExcept("seconds")
	case "calendar":
		if l := len(t.Timezone); l < 1 || l > 128 {
			return bad(id, "calendar timezone is required")
		}
		if _, err := time.LoadLocation(t.Timezone); err != nil || t.Timezone == "Local" {
			return bad(id, "calendar timezone %q is not a known IANA zone", t.Timezone)
		}
		if !localTimeRE.MatchString(t.LocalTime) {
			return bad(id, "calendar localTime must be HH:MM")
		}
		if len(t.DaysOfWeek) < 1 || len(t.DaysOfWeek) > 7 {
			return bad(id, "calendar daysOfWeek must have 1..7 items")
		}
		seen := map[int]bool{}
		for _, d := range t.DaysOfWeek {
			if d < 1 || d > 7 || seen[d] {
				return bad(id, "calendar daysOfWeek must be unique ISO weekdays 1..7")
			}
			seen[d] = true
		}
		if t.GapPolicy != "skip" && t.GapPolicy != "next_valid" {
			return bad(id, "calendar gapPolicy must be skip or next_valid")
		}
		if t.FoldPolicy != "first" && t.FoldPolicy != "second" {
			return bad(id, "calendar foldPolicy must be first or second")
		}
		return emptyExcept("timezone", "localTime", "daysOfWeek", "gapPolicy", "foldPolicy")
	case "event":
		if len(t.Topic) > 128 || !identRE.MatchString(t.Topic) || len(t.EventKind) > 128 || !identRE.MatchString(t.EventKind) {
			return bad(id, "event topic and eventKind are required identifiers")
		}
		return emptyExcept("topic", "eventKind")
	case "dependency":
		if len(t.ScheduleID) > 128 || !identRE.MatchString(t.ScheduleID) {
			return bad(id, "dependency scheduleId is required")
		}
		return emptyExcept("scheduleId")
	case "manual":
		return emptyExcept()
	default:
		return bad(id, "trigger type %q is not supported", t.Type)
	}
}

// ValidateSet validates every manifest and the set as a whole: unique ids,
// every dependsOn / dependency trigger refers to a manifest in the set, and the
// dependency graph (dependsOn plus dependency triggers) is acyclic.
func ValidateSet(ms []Manifest) error {
	byID := map[string]Manifest{}
	for _, m := range ms {
		if err := m.Validate(); err != nil {
			return err
		}
		if _, dup := byID[m.ID]; dup {
			return bad(m.ID, "duplicate schedule id")
		}
		byID[m.ID] = m
	}
	edges := map[string][]string{}
	for _, m := range ms {
		deps := append([]string{}, m.DependsOn...)
		if m.Trigger.Type == "dependency" {
			deps = append(deps, m.Trigger.ScheduleID)
		}
		for _, d := range deps {
			if _, ok := byID[d]; !ok {
				return bad(m.ID, "undeclared dependency %q", d)
			}
		}
		sort.Strings(deps)
		edges[m.ID] = deps
	}
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var visit func(string) error
	visit = func(n string) error {
		color[n] = grey
		for _, d := range edges[n] {
			switch color[d] {
			case grey:
				return bad(n, "dependency cycle through %q", d)
			case white:
				if err := visit(d); err != nil {
					return err
				}
			}
		}
		color[n] = black
		return nil
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if color[id] == white {
			if err := visit(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// Digest is the SHA-256 of the canonical JSON serialization (struct field
// order, no insignificant whitespace). It binds every occurrence, lease
// revision and receipt to the exact manifest content.
func (m Manifest) Digest() string {
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err) // a validated manifest always marshals
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
