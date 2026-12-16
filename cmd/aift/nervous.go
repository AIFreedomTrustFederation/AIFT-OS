package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

const nervousUsage = `Federation Nervous System — durable events, bounded delivery and a read-only projection.

Usage:
  aift nervous <command> [flags]

Commands:
  node register   Enroll a node identity (--id --key-id --capability name=version[=contract])
  node revoke     Revoke a node identity
  node list       List registered nodes and status
  trust-policy    Show or set signed-introduction admission (--introduction-threshold N)
  subscribe       Create a bounded subscriber (--id [--max-pending N] [--max-attempts N])
  publish         Append one validated event (--source --seq --topic --kind --contract)
  deliver         Return due deliveries for a subscriber (does not ack)
  ack             Acknowledge a delivery
  nack            Schedule a retry or dead-letter a delivery
  checkpoint      Show the subscriber checkpoint
  observe         Print the operator projection (--public for the sanitized view)
  attest          Record an independent verifier attestation
  verify          Run integrity checks
  retention       Print retention-policy counts (no deletion)
  backup          Write a hash-manifested backup
  verify-backup   Verify a backup manifest
  restore         Restore a verified backup into an empty directory
  summary         Print aggregate counts
  status          Print store path and counts

Common flags:
  --dir DIR           Store directory (default: nervous-state or AIFT_NERVOUS_DIR)
  --policy-seconds N  Observatory freshness horizon (default: 86400)

Examples:
  aift nervous node register --id node-alpha --key-id <64-hex> --capability compute=1.0.0
  aift nervous subscribe --id worker-a --max-pending 64 --max-attempts 3
  aift nervous publish --source node-alpha --seq 1 --topic cortex.objective.submitted \
      --kind objective.submitted --contract aift.event.objective.v1 \
      --payload '{"objective":"smoke"}'
  aift nervous deliver --subscriber worker-a
  aift nervous ack --subscriber worker-a --id <event-id>
  aift nervous observe
`

type flagSet struct {
	values map[string][]string
	extra  []string
}

func parseFlags(args []string) flagSet {
	f := flagSet{values: map[string][]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			f.extra = append(f.extra, a)
			continue
		}
		if eq := strings.Index(a, "="); eq >= 0 {
			f.values[a[:eq]] = append(f.values[a[:eq]], a[eq+1:])
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			f.values[a] = append(f.values[a], args[i+1])
			i++
			continue
		}
		f.values[a] = append(f.values[a], "true")
	}
	return f
}

func (f flagSet) has(name string) bool {
	_, ok := f.values[name]
	return ok
}

func (f flagSet) string(name string) (string, bool) {
	values := f.values[name]
	if len(values) == 0 {
		return "", false
	}
	return values[len(values)-1], true
}

func (f flagSet) strings(name string) []string {
	return append([]string(nil), f.values[name]...)
}

func (f flagSet) int(name string, fallback int) (int, error) {
	raw, ok := f.string(name)
	if !ok {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("--%s must be an integer: %w", strings.TrimPrefix(name, "--"), err)
	}
	return value, nil
}

func (f flagSet) uint64(name string, fallback uint64) (uint64, error) {
	raw, ok := f.string(name)
	if !ok {
		return fallback, nil
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("--%s must be a non-negative integer: %w", strings.TrimPrefix(name, "--"), err)
	}
	return value, nil
}

func splitNervousDir(args []string) (string, []string) {
	dir := os.Getenv("AIFT_NERVOUS_DIR")
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--dir" && i+1 < len(args):
			dir = args[i+1]
			i++
		case strings.HasPrefix(a, "--dir="):
			dir = strings.TrimPrefix(a, "--dir=")
		default:
			out = append(out, a)
		}
	}
	if dir == "" {
		dir = "nervous-state"
	}
	return dir, out
}

func runNervous(args []string) error {
	if len(args) > 0 && args[0] == "verify-backup" {
		return runNervousVerifyBackup(args[1:])
	}
	if len(args) > 0 && args[0] == "restore" {
		return runNervousRestore(args[1:])
	}
	dir, rest := splitNervousDir(args)
	if len(rest) == 0 {
		fmt.Print(nervousUsage)
		return fmt.Errorf("nervous: missing command")
	}
	store, err := nervous.Open(dir)
	if err != nil {
		return fmt.Errorf("nervous: %w", err)
	}
	defer store.Close()
	switch rest[0] {
	case "node":
		return runNervousNode(store, rest[1:])
	case "subscribe":
		return runNervousSubscribe(store, rest[1:])
	case "publish":
		return runNervousPublish(store, rest[1:])
	case "deliver":
		return runNervousDeliver(store, rest[1:])
	case "ack":
		return runNervousAck(store, rest[1:])
	case "nack":
		return runNervousNack(store, rest[1:])
	case "checkpoint":
		return runNervousCheckpoint(store, rest[1:])
	case "observe":
		return runNervousObserve(store, rest[1:])
	case "attest":
		return runNervousAttest(store, rest[1:])
	case "verify":
		return runNervousVerify(store, rest[1:])
	case "retention":
		return runNervousRetention(store, rest[1:])
	case "digest":
		return runNervousDigest(store, rest[1:])
	case "backup":
		return runNervousBackup(store, rest[1:])
	case "summary":
		return runNervousSummary(store, rest[1:])
	case "status":
		return runNervousStatus(store, dir)
	case "trust-policy":
		return runNervousTrustPolicy(store, rest[1:])
	case "help", "--help", "-h":
		fmt.Print(nervousUsage)
		return nil
	default:
		return fmt.Errorf("nervous: unknown command %q", rest[0])
	}
}

func runNervousNode(store *nervous.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aift nervous node <register|revoke|list>")
	}
	flags := parseFlags(args[1:])
	switch args[0] {
	case "list":
		nodes, err := store.ListNodes()
		if err != nil {
			return err
		}
		return printJSON(nodes)
	case "register":
		id, ok := flags.string("--id")
		if !ok {
			return fmt.Errorf("node register: --id is required")
		}
		keyID, ok := flags.string("--key-id")
		if !ok {
			return fmt.Errorf("node register: --key-id is required")
		}
		node := nervous.Node{ID: id, KeyID: keyID, Status: "active", Note: noteOrEmpty(flags)}
		for _, raw := range flags.strings("--capability") {
			parts := strings.SplitN(raw, "=", 3)
			if len(parts) < 2 || len(parts) > 3 {
				return fmt.Errorf("node register: --capability must be name=version[=contract], got %q", raw)
			}
			cap := nervous.Capability{Name: parts[0], Version: parts[1]}
			if len(parts) == 3 {
				cap.Contract = parts[2]
			}
			node.Capabilities = append(node.Capabilities, cap)
		}
		if err := store.RegisterNode(node, time.Now().UTC()); err != nil {
			return err
		}
		return printJSON(map[string]any{"registered": node.ID, "status": node.Status})
	case "revoke":
		id, ok := flags.string("--id")
		if !ok {
			return fmt.Errorf("node revoke: --id is required")
		}
		if err := store.RevokeNode(id, time.Now().UTC()); err != nil {
			return err
		}
		return printJSON(map[string]any{"revoked": id})
	default:
		return fmt.Errorf("nervous node: unknown command %q", args[0])
	}
}

func noteOrEmpty(flags flagSet) string {
	value, _ := flags.string("--note")
	return value
}

func runNervousSubscribe(store *nervous.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aift nervous subscribe --id <subscriber> [--max-pending N] [--max-attempts N]")
	}
	flags := parseFlags(args)
	id, ok := flags.string("--id")
	if !ok {
		return fmt.Errorf("subscribe: --id is required")
	}
	maxPending, err := flags.int("--max-pending", nervous.DefaultMaxPending)
	if err != nil {
		return err
	}
	maxAttempts, err := flags.int("--max-attempts", nervous.DefaultMaxAttempts)
	if err != nil {
		return err
	}
	sub := nervous.Subscription{
		ID:          id,
		MaxPending:  maxPending,
		MaxAttempts: maxAttempts,
		Topics:      flags.strings("--topic"),
	}
	for _, raw := range flags.strings("--visibility") {
		sub.Visibilities = append(sub.Visibilities, nervous.Visibility(raw))
	}
	stored, err := store.Subscribe(sub, time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(stored)
}

func runNervousPublish(store *nervous.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aift nervous publish --source --seq --topic --kind --contract [flags]")
	}
	flags := parseFlags(args)
	source, ok := flags.string("--source")
	if !ok {
		return fmt.Errorf("publish: --source is required")
	}
	seq, err := flags.uint64("--seq", 0)
	if err != nil {
		return err
	}
	topic, ok := flags.string("--topic")
	if !ok {
		return fmt.Errorf("publish: --topic is required")
	}
	kind, ok := flags.string("--kind")
	if !ok {
		return fmt.Errorf("publish: --kind is required")
	}
	contract, ok := flags.string("--contract")
	if !ok {
		return fmt.Errorf("publish: --contract is required")
	}
	eventID, _ := flags.string("--id")
	if eventID == "" {
		eventID = newEventID()
	}
	contractVersion, err := flags.int("--contract-version", 1)
	if err != nil {
		return err
	}
	classification, _ := flags.string("--classification")
	if classification == "" {
		classification = string(nervous.ClassificationVerified)
	}
	visibility, _ := flags.string("--visibility")
	if visibility == "" {
		visibility = string(nervous.VisibilityPrivate)
	}
	payload, _ := flags.string("--payload")
	if payload == "" {
		payload = "{}"
	}
	headers := map[string]string{}
	for _, raw := range flags.strings("--header") {
		eq := strings.Index(raw, "=")
		if eq <= 0 {
			return fmt.Errorf("publish: --header must be key=value, got %q", raw)
		}
		headers[raw[:eq]] = raw[eq+1:]
	}
	event := nervous.Envelope{
		ID:              eventID,
		Schema:          nervous.EventSchema,
		Topic:           topic,
		Kind:            kind,
		Source:          source,
		SourceSeq:       seq,
		Subject:         stringFlag(flags, "--subject"),
		CorrelationID:   stringFlag(flags, "--correlation"),
		CausationID:     stringFlag(flags, "--causation"),
		Contract:        contract,
		ContractVersion: contractVersion,
		Classification:  nervous.Classification(classification),
		Visibility:      nervous.Visibility(visibility),
		OccurredAt:      time.Now().UTC(),
		Payload:         json.RawMessage(payload),
		Headers:         headers,
	}
	stored, err := store.Publish(event, time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(stored)
}

func stringFlag(flags flagSet, name string) string {
	value, _ := flags.string(name)
	return value
}

func newEventID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("evt-%d", time.Now().UnixNano())
	}
	return "evt-" + hex.EncodeToString(buf[:])
}

func runNervousDeliver(store *nervous.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aift nervous deliver --subscriber <id> [--limit N]")
	}
	flags := parseFlags(args)
	subscriber, ok := flags.string("--subscriber")
	if !ok {
		return fmt.Errorf("deliver: --subscriber is required")
	}
	limit, err := flags.int("--limit", 0)
	if err != nil {
		return err
	}
	deliveries, err := store.Deliver(subscriber, limit, time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(map[string]any{"subscriber": subscriber, "deliveries": deliveries})
}

func runNervousAck(store *nervous.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aift nervous ack --subscriber <id> --id <event-id>")
	}
	flags := parseFlags(args)
	subscriber, ok := flags.string("--subscriber")
	if !ok {
		return fmt.Errorf("ack: --subscriber is required")
	}
	eventID, ok := flags.string("--id")
	if !ok {
		return fmt.Errorf("ack: --id is required")
	}
	if err := store.Ack(subscriber, eventID, time.Now().UTC()); err != nil {
		return err
	}
	return printJSON(map[string]any{"subscriber": subscriber, "event_id": eventID, "state": "acked"})
}

func runNervousNack(store *nervous.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aift nervous nack --subscriber <id> --id <event-id> [--error TEXT]")
	}
	flags := parseFlags(args)
	subscriber, ok := flags.string("--subscriber")
	if !ok {
		return fmt.Errorf("nack: --subscriber is required")
	}
	eventID, ok := flags.string("--id")
	if !ok {
		return fmt.Errorf("nack: --id is required")
	}
	reason, _ := flags.string("--error")
	delivery, err := store.Nack(subscriber, eventID, reason, time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(delivery)
}

func runNervousCheckpoint(store *nervous.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aift nervous checkpoint --subscriber <id>")
	}
	flags := parseFlags(args)
	subscriber, ok := flags.string("--subscriber")
	if !ok {
		return fmt.Errorf("checkpoint: --subscriber is required")
	}
	ck, err := store.Checkpoint(subscriber, time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(ck)
}

func policySeconds(flags flagSet, fallback time.Duration) int {
	value, err := flags.int("--policy-seconds", int(fallback.Seconds()))
	if err != nil {
		return int(fallback.Seconds())
	}
	return value
}

func runNervousObserve(store *nervous.Store, args []string) error {
	flags := parseFlags(args)
	if flags.has("--public") {
		observationSet, err := store.ObservePublic(time.Now().UTC(), time.Duration(policySeconds(flags, nervous.DefaultFreshness))*time.Second)
		if err != nil {
			return err
		}
		return printJSON(observationSet)
	}
	policySecondsValue := policySeconds(flags, nervous.DefaultFreshness)
	observationSet, err := store.ObservationSet(time.Now().UTC(), time.Duration(policySecondsValue)*time.Second)
	if err != nil {
		return err
	}
	return printJSON(observationSet)
}

func runNervousSummary(store *nervous.Store, args []string) error {
	summary, err := store.Summary(time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(summary)
}

func runNervousAttest(store *nervous.Store, args []string) error {
	flags := parseFlags(args)
	eventID, ok := flags.string("--event")
	if !ok {
		return fmt.Errorf("attest: --event is required")
	}
	verifier, ok := flags.string("--verifier")
	if !ok {
		return fmt.Errorf("attest: --verifier is required")
	}
	keyID, ok := flags.string("--key")
	if !ok {
		return fmt.Errorf("attest: --key is required")
	}
	digest, ok := flags.string("--digest")
	if !ok {
		return fmt.Errorf("attest: --digest is required")
	}
	method, _ := flags.string("--method")
	if method == "" {
		method = "digest-sha256"
	}
	att, err := store.RecordAttestation(nervous.AttestationInput{
		ID:            stringFlag(flags, "--id"),
		EventID:       eventID,
		VerifierNode:  verifier,
		VerifierKeyID: keyID,
		Method:        method,
		EventDigest:   digest,
		ObservedAt:    time.Now().UTC(),
		Note:          stringFlag(flags, "--note"),
	}, time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(att)
}

func runNervousDigest(store *nervous.Store, args []string) error {
	flags := parseFlags(args)
	eventID, ok := flags.string("--id")
	if !ok {
		return fmt.Errorf("digest: --id is required")
	}
	digest, err := store.EventDigest(eventID)
	if err != nil {
		return err
	}
	return printJSON(map[string]string{"id": eventID, "digest": digest})
}

func runNervousVerify(store *nervous.Store, args []string) error {
	report := store.Verify()
	if err := printJSON(report); err != nil {
		return err
	}
	if report.Status != "ok" {
		return fmt.Errorf("nervous: integrity check failed")
	}
	return nil
}

func runNervousRetention(store *nervous.Store, args []string) error {
	flags := parseFlags(args)
	maxAge, err := time.ParseDuration(stringFlagDefault(flags, "--max-age", "0"))
	if err != nil {
		return err
	}
	maxEvents, err := flags.int("--max-events", 0)
	if err != nil {
		return err
	}
	report := store.RetentionReport(time.Now().UTC(), nervous.RetentionPolicy{MaxAge: maxAge, MaxEvents: maxEvents})
	return printJSON(report)
}

func stringFlagDefault(flags flagSet, name, fallback string) string {
	value, ok := flags.string(name)
	if !ok {
		return fallback
	}
	return value
}

func runNervousBackup(store *nervous.Store, args []string) error {
	flags := parseFlags(args)
	dest, ok := flags.string("--dest")
	if !ok {
		return fmt.Errorf("backup: --dest is required")
	}
	manifest, err := nervous.Backup(store, dest)
	if err != nil {
		return err
	}
	return printJSON(manifest)
}

func runNervousVerifyBackup(args []string) error {
	flags := parseFlags(args)
	dir, ok := flags.string("--dir")
	if !ok {
		return fmt.Errorf("verify-backup: --dir is required")
	}
	manifest, err := nervous.VerifyBackup(dir)
	if err != nil {
		return err
	}
	return printJSON(manifest)
}

func runNervousRestore(args []string) error {
	flags := parseFlags(args)
	from, ok := flags.string("--from")
	if !ok {
		return fmt.Errorf("restore: --from is required")
	}
	to, ok := flags.string("--to")
	if !ok {
		return fmt.Errorf("restore: --to is required")
	}
	store, err := nervous.RestoreBackup(from, to)
	if err != nil {
		return err
	}
	defer store.Close()
	summary, err := store.Summary(time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(map[string]any{"restored": to, "summary": summary})
}

func runNervousStatus(store *nervous.Store, dir string) error {
	summary, err := store.Summary(time.Now().UTC())
	if err != nil {
		return err
	}
	return printJSON(map[string]any{"store": dir, "summary": summary})
}

func runNervousTrustPolicy(store *nervous.Store, args []string) error {
	fs := flag.NewFlagSet("nervous trust-policy", flag.ContinueOnError)
	threshold := fs.Int("introduction-threshold", 0, "distinct introducer signatures required to admit a node (>=1)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *threshold < 0 {
		return fmt.Errorf("trust-policy: --introduction-threshold must be >= 1")
	}
	if *threshold > 0 {
		if err := store.SetTrustPolicy(nervous.TrustPolicy{IntroductionThreshold: *threshold}); err != nil {
			return err
		}
	}
	return printJSON(store.TrustPolicy())
}
