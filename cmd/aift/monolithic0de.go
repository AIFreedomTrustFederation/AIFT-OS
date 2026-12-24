package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

const monolithic0deVersion = "0.1.0"

// m0SplitDir extracts --dir DIR / --dir=DIR (or AIFT_MONOLITHIC0DE_DIR) from
// the arguments and returns the remaining positional/flag arguments.
func m0SplitDir(args []string) (string, []string) {
	dir := os.Getenv("AIFT_MONOLITHIC0DE_DIR")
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
		dir = "monolithic0de-state"
	}
	return dir, out
}

func m0Flags(args []string) (map[string]string, []string) {
	flags := map[string]string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			pos = append(pos, a)
			continue
		}
		if eq := strings.Index(a, "="); eq >= 0 {
			flags[a[:eq]] = a[eq+1:]
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			flags[a] = args[i+1]
			i++
			continue
		}
		flags[a] = "true"
	}
	return flags, pos
}

func m0Open(args []string) (*monolithic0de.Store, string, error) {
	dir, _ := m0SplitDir(args)
	s, err := monolithic0de.Open(dir, monolithic0de.ServerClock())
	if err != nil {
		return nil, dir, err
	}
	return s, dir, nil
}

func m0Need(flags map[string]string, names ...string) (string, error) {
	for _, n := range names {
		if v := strings.TrimSpace(flags["--"+n]); v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("missing --%s", names[0])
}

func m0Duration(flags map[string]string, name string, def time.Duration) (time.Duration, error) {
	v := flags["--"+name]
	if v == "" || v == "true" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("--%s must be a duration (e.g. 600s): %w", name, err)
	}
	return d, nil
}

func m0Int(flags map[string]string, name string, def int) (int, error) {
	v := flags["--"+name]
	if v == "" || v == "true" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("--%s must be an integer: %w", name, err)
	}
	return n, nil
}

func runMonolithic0de(args []string) error {
	if len(args) == 0 {
		return m0Usage()
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "status":
		s, dir, err := m0Open(rest)
		if err != nil {
			return err
		}
		st, err := s.Status()
		if err != nil {
			return err
		}
		return printJSON(map[string]any{
			"module":                    "monolithic0de",
			"version":                   monolithic0deVersion,
			"ulpStandardSeconds":        int(monolithic0de.StandardLease / time.Second),
			"storePath":                 dir,
			"status":                    st,
			"capabilities":              []string{"lease acquire", "lease inspect", "lease renew", "lease release", "lease check", "lease revoke", "recover", "audit", "ULP-002 principals/delegations", "ULP-002 authenticated REST+MCP interface (serve)", "Living Index projection (index)"},
			"notEnabledInThisIncrement": []string{"distributed consensus/replication", "work queue", "UXI", "Compose install/upgrade/rollback"},
		})
	case "node":
		if len(rest) == 0 || rest[0] != "list" {
			return fmt.Errorf("usage: aift monolithic0de node list [--dir DIR]")
		}
		s, dir, err := m0Open(rest[1:])
		if err != nil {
			return err
		}
		st, err := s.Status()
		if err != nil {
			return err
		}
		// The local node identity is real; the remote registry is not enabled
		// in this increment and is reported empty rather than simulated.
		return printJSON(map[string]any{
			"module":  "monolithic0de",
			"version": monolithic0deVersion,
			"local":   map[string]any{"node": st.Node, "storePath": dir},
			"remote":  []any{},
			"note":    "remote node registry not enabled in this increment; no simulated nodes",
		})
	case "lease":
		if len(rest) == 0 {
			return fmt.Errorf("usage: aift monolithic0de lease <acquire|inspect|renew|release|check> ...")
		}
		return m0Lease(rest[0], rest[1:])
	case "recover":
		s, dir, err := m0Open(rest)
		if err != nil {
			return err
		}
		report, err := s.Recover()
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"module": "monolithic0de", "version": monolithic0deVersion, "report": report, "storePath": dir})
	case "audit":
		s, dir, err := m0Open(rest)
		if err != nil {
			return err
		}
		flags, _ := m0Flags(rest)
		limit := 50
		if v := flags["--limit"]; v != "" && v != "true" {
			if n, err := strconv.Atoi(v); err == nil {
				limit = n
			}
		}
		entries, err := s.Audit(limit)
		if err != nil {
			return err
		}
		verifyErr := s.VerifyAudit()
		return printJSON(map[string]any{
			"module":        "monolithic0de",
			"version":       monolithic0deVersion,
			"storePath":     dir,
			"auditVerified": verifyErr == nil,
			"auditHead": func() string {
				if len(entries) > 0 {
					return entries[len(entries)-1].Hash
				}
				return ""
			}(),
			"entries": entries,
		})
	case "backup":
		flags, _ := m0Flags(rest)
		out, err := m0Need(flags, "out")
		if err != nil {
			return fmt.Errorf("usage: aift monolithic0de backup --out DIR [--dir DIR]")
		}
		s, dir, err := m0Open(rest)
		if err != nil {
			return err
		}
		m, err := s.Backup(out)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"module": "monolithic0de", "version": monolithic0deVersion, "storePath": dir, "backup": out, "manifest": m})
	case "verify-backup":
		flags, _ := m0Flags(rest)
		in, err := m0Need(flags, "backup")
		if err != nil {
			return fmt.Errorf("usage: aift monolithic0de verify-backup --backup DIR")
		}
		m, err := monolithic0de.VerifyBackup(in, monolithic0de.ServerClock())
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"module": "monolithic0de", "version": monolithic0deVersion, "backup": in, "verified": true, "manifest": m})
	case "issuer", "principal", "delegation", "serve", "index", "oauth":
		return m0ULP002(sub, rest)
	case "work":
		return fmt.Errorf("work queue is not enabled in this increment (ULP-001 leases are); see the increment ledger")
	case "help", "--help", "-h":
		return m0Usage()
	default:
		return fmt.Errorf("unknown monolithic0de subcommand %q (see: aift monolithic0de help)", sub)
	}
}

func m0Usage() error {
	return printJSON(map[string]any{
		"module":             "monolithic0de",
		"version":            monolithic0deVersion,
		"ulpStandardSeconds": int(monolithic0de.StandardLease / time.Second),
		"commands": []string{
			"status",
			"node list",
			"lease acquire --holder H --scope S --revision R [--request-id ID] [--ttl 600s] [--max-renewals N] [--max-lifetime 1h]",
			"lease inspect --id ID",
			"lease renew --id ID --holder H --fencing N [--request-id ID] [--ttl 600s]",
			"lease release --id ID --holder H --fencing N [--request-id ID]",
			"lease check --id ID --holder H --fencing N --scope S --revision R",
			"recover [--dir DIR]",
			"audit [--limit N] [--dir DIR]",
			"backup --out DIR [--dir DIR]                      (verified copy of state, anchor and witness; restore by opening the copy in a new directory)",
			"verify-backup --backup DIR",
			"lease revoke --id ID --by OPERATOR [--reason R]   (ULP-002 operator revocation, cascades to children)",
			"issuer init|show                                  (ULP-002 store-local Ed25519 receipt issuer; explicit operator action)",
			"principal enroll --id kind:name --kind K --by OPERATOR [--public-key B64|--public-key-file F] [--token-file F|--token-sha256 HEX|--oauth-only] [--display-name N]",
			"principal list | principal revoke --id ID --by OPERATOR [--reason R]",
			"delegation grant --principal ID --scope S[,S] --ops OP[,OP] --by OPERATOR [--authority REF] [--max-lifetime 8h] [--max-child-depth 2]",
			"delegation list [--principal ID] | delegation revoke --id ID --by OPERATOR [--reason R]",
			"serve [--addr 127.0.0.1:8790] [--tls-cert F --tls-key F] [--public-base-url URL] [--oauth] [--oauth-authorization-server URL]",
			"oauth pending | oauth approve --request ID --principal ID --by OPERATOR | oauth deny --request ID --by OPERATOR",
			"oauth grants | oauth revoke-grant --id ID --by OPERATOR | oauth clients | oauth client-add --client-id ID --redirect-uri URL[,URL] [--name N]",
			"index                                             (Universal Living Index projection, public view)",
			"work discover|claim|execute|verify|complete (not enabled in this increment)",
		},
		"note": "Read-only commands (status, node list, inspect, audit) do not require a lease. Every protected mutation must pass lease check at the mutation boundary.",
	})
}

func m0Lease(sub string, args []string) error {
	flags, _ := m0Flags(args)
	s, _, err := m0Open(args)
	if err != nil {
		return err
	}
	switch sub {
	case "acquire":
		holder, err := m0Need(flags, "holder")
		if err != nil {
			return err
		}
		scope := flags["--scope"]
		if scope == "" && flags["--parent"] != "" {
			parent, err := s.Inspect(flags["--parent"])
			if err != nil {
				return err
			}
			scope = parent.Scope + monolithic0de.WorkerChildSuffix
		}
		if scope == "" {
			return fmt.Errorf("missing --scope (or --parent with a derivable child scope)")
		}
		rev, err := m0Need(flags, "revision")
		if err != nil {
			return err
		}
		ttl, err := m0Duration(flags, "ttl", 0)
		if err != nil {
			return err
		}
		maxRenewals, err := m0Int(flags, "max-renewals", 0)
		if err != nil {
			return err
		}
		maxLifetime, err := m0Duration(flags, "max-lifetime", 0)
		if err != nil {
			return err
		}
		l, result, err := s.Acquire(monolithic0de.AcquireRequest{
			RequestID:     flags["--request-id"],
			Holder:        holder,
			Scope:         scope,
			Revision:      rev,
			ParentLeaseID: flags["--parent"],
			TTL:           ttl,
			MaxRenewals:   maxRenewals,
			MaxLifetime:   maxLifetime,
		})
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"module": "monolithic0de", "version": monolithic0deVersion, "result": result, "lease": l})
	case "inspect":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		l, err := s.Inspect(id)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"module": "monolithic0de", "version": monolithic0deVersion, "lease": l})
	case "renew":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		holder, err := m0Need(flags, "holder")
		if err != nil {
			return err
		}
		fencing, err := strconv.ParseInt(flags["--fencing"], 10, 64)
		if err != nil {
			return fmt.Errorf("--fencing must be an integer")
		}
		ttl, err := m0Duration(flags, "ttl", 0)
		if err != nil {
			return err
		}
		l, err := s.Renew(monolithic0de.RenewRequest{RequestID: flags["--request-id"], LeaseID: id, Holder: holder, Fencing: fencing, TTL: ttl})
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"module": "monolithic0de", "version": monolithic0deVersion, "lease": l})
	case "release":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		holder, err := m0Need(flags, "holder")
		if err != nil {
			return err
		}
		fencing, err := strconv.ParseInt(flags["--fencing"], 10, 64)
		if err != nil {
			return fmt.Errorf("--fencing must be an integer")
		}
		l, err := s.Release(monolithic0de.ReleaseRequest{RequestID: flags["--request-id"], LeaseID: id, Holder: holder, Fencing: fencing})
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"module": "monolithic0de", "version": monolithic0deVersion, "lease": l})
	case "revoke":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		by, err := m0Need(flags, "by")
		if err != nil {
			return err
		}
		n, err := s.RevokeLease(id, by, flags["--reason"])
		if err != nil {
			return err
		}
		l, _ := s.Inspect(id)
		return printJSON(map[string]any{"module": "monolithic0de", "version": monolithic0deVersion, "revoked": n, "lease": l})
	case "check":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		holder, err := m0Need(flags, "holder")
		if err != nil {
			return err
		}
		fencing, err := strconv.ParseInt(flags["--fencing"], 10, 64)
		if err != nil {
			return fmt.Errorf("--fencing must be an integer")
		}
		scope, err := m0Need(flags, "scope")
		if err != nil {
			return err
		}
		rev, err := m0Need(flags, "revision")
		if err != nil {
			return err
		}
		d, err := s.CheckMutation(monolithic0de.MutationRequest{LeaseID: id, Holder: holder, Fencing: fencing, Scope: scope, Revision: rev})
		if err != nil {
			return err
		}
		if !d.Allowed {
			_ = printJSON(map[string]any{"allowed": false, "reason": d.Reason, "lease": d.Lease})
			return fmt.Errorf("mutation denied: %s", d.Reason)
		}
		return printJSON(map[string]any{"allowed": true, "lease": d.Lease})
	default:
		return fmt.Errorf("unknown lease subcommand %q", sub)
	}
}
