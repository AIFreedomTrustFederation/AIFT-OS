package main

import (
	"context"
	"fmt"
	"os"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/automationstatus"
)

func runAutomation(args []string) error {
	if len(args) != 1 || args[0] != "status" {
		return fmt.Errorf("usage: aift automation status")
	}
	snapshot := automationstatus.Observe(context.Background(), os.Getenv("AIFT_AUTOMATION_URL"))
	if err := printJSON(snapshot); err != nil {
		return err
	}
	if snapshot.State != "observed" {
		return fmt.Errorf("automation worker status: %s", snapshot.State)
	}
	return nil
}
