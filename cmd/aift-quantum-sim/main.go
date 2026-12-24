// aift-quantum-sim emits a deterministic ideal simulation, never hardware evidence.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/quantumnet"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: aift-quantum-sim (simulation only)")
		os.Exit(2)
	}
	e := json.NewEncoder(os.Stdout)
	e.SetIndent("", "  ")
	if err := e.Encode(quantumnet.SimulateSwap()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
