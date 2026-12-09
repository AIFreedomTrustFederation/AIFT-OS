package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/modules"
)

const maxPlanInput = 4 << 20

// readPlanMap rejects duplicate IDs (including nested dependency keys), unknown
// fields, trailing JSON, null roots and oversized files. No input is modified.
func readPlanMap(path string, dst any) error {
	f, err := openRegularPlanInput(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPlanInput+1))
	if err != nil {
		return err
	}
	if len(data) > maxPlanInput {
		return errors.New("plan input exceeds 4 MiB")
	}
	return decodePlanMap(data, dst)
}

func runModulesPlan(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("aiftd modules plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	desiredPath := flags.String("desired", "", "desired release pins JSON file")
	installedPath := flags.String("installed", "", "installed digests JSON file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *desiredPath == "" || *installedPath == "" || flags.NArg() != 0 {
		return errors.New("usage: aiftd modules plan --desired FILE --installed FILE")
	}
	var desired map[string]modules.ReleasePin
	var installed map[string]string
	if err := readPlanMap(*desiredPath, &desired); err != nil {
		return fmt.Errorf("desired: %w", err)
	}
	if err := readPlanMap(*installedPath, &installed); err != nil {
		return fmt.Errorf("installed: %w", err)
	}
	p, err := modules.PlanDependencies(desired, installed)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(p)
}
