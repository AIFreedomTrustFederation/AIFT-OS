package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/modulectl"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

type moduleCLIOptions struct {
	root         string
	spec         string
	manifest     string
	binary       string
	stateDir     string
	toSpec       string
	lease        string
	holder       string
	fencing      int64
	scope        string
	revision     string
	ulpStore     string
	dataDeletion bool
	backupPath   string
	reason       string
	grant        string
}

func runModules(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aift modules <list|inspect|diagnose|install|configure|initialize|start|stop|restart|backup|restore|recover|remove|upgrade> [flags]")
	}
	op := args[0]
	fs := flag.NewFlagSet("modules "+op, flag.ContinueOnError)
	var o moduleCLIOptions
	fs.StringVar(&o.root, "root", "", "lifecycle root directory")
	fs.StringVar(&o.spec, "spec", "", "lifecycle spec JSON")
	fs.StringVar(&o.manifest, "manifest", "", "existing module manifest JSON")
	fs.StringVar(&o.binary, "binary", "", "module executable for manifest conversion")
	fs.StringVar(&o.stateDir, "state-dir", "", "persistent state directory")
	fs.StringVar(&o.toSpec, "to-spec", "", "target spec JSON for upgrade")
	fs.StringVar(&o.lease, "lease", "", "Monolithic0de lease ID")
	fs.StringVar(&o.holder, "holder", "", "lease holder")
	fs.Int64Var(&o.fencing, "fencing", 0, "lease fencing token")
	fs.StringVar(&o.scope, "scope", "", "lease scope")
	fs.StringVar(&o.revision, "revision", "", "lease exact revision")
	fs.StringVar(&o.ulpStore, "ulp-store", "", "Monolithic0de store directory")
	fs.BoolVar(&o.dataDeletion, "data-deletion", false, "explicitly delete persistent data on remove")
	fs.StringVar(&o.backupPath, "backup", "", "backup path for restore")
	fs.StringVar(&o.reason, "reason", "", "backup reason")
	fs.StringVar(&o.grant, "grant", "", "transaction grant JSON for compound operations")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if o.root == "" {
		return fmt.Errorf("--root is required")
	}
	if op == "list" {
		return listModules(o.root)
	}
	m, err := loadModuleManager(o)
	if err != nil {
		return err
	}
	if isMutation(op) {
		var auth modulectl.Authorizer
		var err error
		if o.grant != "" {
			auth, err = transactionAuthorizer(o)
		} else {
			auth, err = moduleAuthorizer(op, o)
		}
		if err != nil {
			return err
		}
		m.Authorizer = auth
		// Compound transactions require an authoritative multi-revision grant.
		compound := op == "upgrade" || op == "restore" || op == "recover" || (op == "remove" && o.dataDeletion)
		if compound && o.grant == "" {
			return fmt.Errorf("%s requires a verified transaction grant (--grant) and --ulp-store", op)
		}
	}
	switch op {
	case "inspect":
		st, err := m.Inspect()
		if err != nil {
			return err
		}
		return printJSON(st)
	case "diagnose":
		d, err := m.Diagnose()
		if err != nil {
			return err
		}
		return printJSON(d)
	case "install":
		st, err := m.Install()
		if err != nil {
			return err
		}
		return printJSON(st)
	case "configure":
		st, err := m.Configure()
		if err != nil {
			return err
		}
		return printJSON(st)
	case "initialize":
		st, err := m.Initialize()
		if err != nil {
			return err
		}
		return printJSON(st)
	case "start":
		st, err := m.Start()
		if err != nil {
			return err
		}
		return printJSON(st)
	case "stop":
		st, err := m.Stop()
		if err != nil {
			return err
		}
		return printJSON(st)
	case "restart":
		st, err := m.Restart()
		if err != nil {
			return err
		}
		return printJSON(st)
	case "backup":
		if o.reason == "" {
			o.reason = "cli"
		}
		info, err := m.Backup(o.reason)
		if err != nil {
			return err
		}
		return printJSON(info)
	case "restore":
		if o.backupPath == "" {
			return fmt.Errorf("restore requires --backup PATH")
		}
		restored, err := m.Restore(o.backupPath, modulectl.RestoreOptions{Start: true})
		if err != nil {
			return err
		}
		return printJSON(restored)
	case "recover":
		st, err := m.Recover(modulectl.RecoverOptions{Start: true})
		if err != nil {
			return err
		}
		return printJSON(st)
	case "remove":
		st, err := m.Remove(modulectl.RemoveOptions{DeletePersistentData: o.dataDeletion})
		if err != nil {
			return err
		}
		return printJSON(st)
	case "upgrade":
		var target modulectl.Spec
		if o.toSpec == "" {
			return fmt.Errorf("upgrade requires --to-spec")
		}
		data, err := os.ReadFile(o.toSpec)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &target); err != nil {
			return err
		}
		st, err := m.Upgrade(target, modulectl.UpgradeOptions{RollbackOnFailure: true})
		if err != nil {
			return err
		}
		return printJSON(st)
	default:
		return fmt.Errorf("unknown modules operation %q", op)
	}
}

func isMutation(op string) bool {
	switch op {
	case "install", "configure", "initialize", "start", "stop", "restart", "backup", "restore", "recover", "remove", "upgrade":
		return true
	}
	return false
}

func transactionAuthorizer(o moduleCLIOptions) (modulectl.Authorizer, error) {
	if o.ulpStore == "" {
		return nil, fmt.Errorf("--ulp-store is required with --grant")
	}
	data, err := os.ReadFile(o.grant)
	if err != nil {
		return nil, err
	}
	var grant modulectl.TransactionGrant
	if err := json.Unmarshal(data, &grant); err != nil {
		return nil, fmt.Errorf("parse transaction grant: %w", err)
	}
	if grant.Schema != modulectl.TransactionSchema {
		return nil, fmt.Errorf("unsupported transaction grant schema %q", grant.Schema)
	}
	if err := modulectl.VerifyIssuedTransactionGrant(o.root, grant); err != nil {
		return nil, err
	}
	store, err := monolithic0de.Open(o.ulpStore, nil)
	if err != nil {
		return nil, err
	}
	return &modulectl.TransactionAuthorizer{Grant: grant, Store: store, Root: o.root}, nil
}

func moduleAuthorizer(op string, o moduleCLIOptions) (modulectl.Authorizer, error) {
	if o.lease == "" || o.holder == "" || o.scope == "" || o.revision == "" || o.ulpStore == "" || o.fencing == 0 {
		return nil, fmt.Errorf("ULP-001 authorization required for %s: set --lease --holder --fencing --scope --revision --ulp-store (acquire with `aift monolithic0de lease acquire` or the Monolithic0de API)", op)
	}
	store, err := monolithic0de.Open(o.ulpStore, nil)
	if err != nil {
		return nil, err
	}
	ops := []string{op}
	switch op {
	case "restart":
		ops = []string{"restart", "stop", "start"}
	case "remove":
		ops = []string{"remove", "stop"}
	}
	return &modulectl.ULPAuthorizer{
		Store: store, Holder: o.holder, Scope: o.scope, LeaseID: o.lease,
		Fencing: o.fencing, Revision: o.revision, Operations: ops,
	}, nil
}

func loadModuleManager(o moduleCLIOptions) (*modulectl.Manager, error) {
	var spec modulectl.Spec
	var err error
	if o.spec != "" {
		data, readErr := os.ReadFile(o.spec)
		if readErr != nil {
			return nil, readErr
		}
		if err := json.Unmarshal(data, &spec); err != nil {
			return nil, fmt.Errorf("parse lifecycle spec: %w", err)
		}
	} else if o.manifest != "" {
		spec, err = modulectl.SpecFromModuleManifest(o.manifest, o.binary, o.stateDir)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, fmt.Errorf("provide --spec or --manifest")
	}
	return modulectl.New(spec, o.root, nil)
}

func listModules(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	type row struct {
		ID        string `json:"id"`
		Version   string `json:"version,omitempty"`
		Phase     string `json:"phase,omitempty"`
		Revision  int64  `json:"revision,omitempty"`
		Installed bool   `json:"installed"`
	}
	rows := make([]row, 0)
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == ".lifecycle.lock" {
			continue
		}
		statePath := filepath.Join(root, entry.Name(), "state.json")
		data, err := os.ReadFile(statePath)
		if err != nil {
			continue
		}
		var st struct {
			ModuleID string `json:"module_id"`
			Version  string `json:"version"`
			Revision int64  `json:"revision"`
			Phase    string `json:"phase"`
		}
		if err := json.Unmarshal(data, &st); err != nil {
			continue
		}
		rows = append(rows, row{ID: st.ModuleID, Version: st.Version, Phase: st.Phase, Revision: st.Revision, Installed: st.Revision > 0})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return printJSON(map[string]any{"root": root, "modules": rows, "checked_at": time.Now().UTC().Format(time.RFC3339)})
}
