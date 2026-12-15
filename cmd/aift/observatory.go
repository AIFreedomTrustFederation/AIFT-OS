package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/observatory"
)

const observatoryUsage = `Read-only Observatory HTTP API.

Usage:
  aift observatory serve --dir DIR --addr ADDR [--policy-seconds 86400] [--public-only]

Endpoints:
  GET /v1/healthz
  GET /v1/observations?limit=&cursor=&topic=&source=&classification=&stale_only=
  GET /v1/summary
  GET /v1/status
  GET /v1/public/observations?limit=&cursor=&topic=&classification=&stale_only=
  GET /v1/public/summary

Public endpoints omit sources, subjects, correlation IDs, payloads and routing
metadata; event IDs are stable tokens.
`

func runObservatory(args []string) error {
	if len(args) == 0 {
		fmt.Print(observatoryUsage)
		return fmt.Errorf("observatory: missing command")
	}
	if args[0] != "serve" {
		return fmt.Errorf("observatory: unknown command %q", args[0])
	}
	fs := flag.NewFlagSet("observatory serve", flag.ContinueOnError)
	storeDir := fs.String("dir", "nervous-state", "nervous store directory")
	addr := fs.String("addr", "127.0.0.1:8080", "listen address")
	policySeconds := fs.Int("policy-seconds", 86400, "freshness policy in seconds")
	publicOnly := fs.Bool("public-only", false, "serve only public endpoints")
	operatorTokenEnv := fs.String("operator-token-env", "AIFT_OBSERVER_OPERATOR_TOKEN", "env var holding the operator bearer token")
	publicTokenEnv := fs.String("public-token-env", "AIFT_OBSERVER_PUBLIC_TOKEN", "env var holding the optional public bearer token")
	workspaceTokenEnv := fs.String("workspace-token-env", "AIFT_OBSERVER_WORKSPACE_TOKEN", "env var holding the optional workspace bearer token")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	operatorToken := os.Getenv(*operatorTokenEnv)
	publicToken := os.Getenv(*publicTokenEnv)
	workspaceToken := os.Getenv(*workspaceTokenEnv)
	if !*publicOnly && operatorToken == "" {
		return fmt.Errorf("observatory serve: set %s or use --public-only", *operatorTokenEnv)
	}
	server, err := observatory.New(observatory.Config{
		StoreDir:       *storeDir,
		Policy:         time.Duration(*policySeconds) * time.Second,
		PublicOnly:     *publicOnly,
		OperatorToken:  operatorToken,
		PublicToken:    publicToken,
		WorkspaceToken: workspaceToken,
	})
	if err != nil {
		return err
	}
	defer func() { _ = server.Close() }()
	printJSON(map[string]string{"status": "listening", "addr": *addr, "store": *storeDir})
	serverHTTP := &http.Server{Addr: *addr, Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second}
	return serverHTTP.ListenAndServe()
}
