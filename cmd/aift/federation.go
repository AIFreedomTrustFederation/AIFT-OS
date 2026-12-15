package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/observatory"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/transport"
)

const federationUsage = `Run the authenticated transport and read-only Observatory under one store owner.

Usage:
  aift federation serve --store DIR --ca DIR --cert PATH --key PATH --addr ADDR \
    --observatory-addr ADDR [--crl DIR] [--policy-seconds 86400] [--public-only] \
    [--operator-token-env VAR] [--public-token-env VAR] [--workspace-token-env VAR]

The process opens the nervous store once and shares it with both the native
transport and the HTTP Observatory. Operator endpoints require the bearer token
in --operator-token-env (default AIFT_OBSERVER_OPERATOR_TOKEN); public endpoints
are optional-token via --public-token-env.
`

func runFederation(args []string) error {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Print(federationUsage)
		return fmt.Errorf("federation: expected 'serve'")
	}
	fs := flag.NewFlagSet("federation serve", flag.ContinueOnError)
	storeDir := fs.String("store", "", "nervous store directory (required)")
	caDir := fs.String("ca", "", "CA directory (required)")
	certPath := fs.String("cert", "", "server certificate PEM (required)")
	keyPath := fs.String("key", "", "server private key PEM (required)")
	addr := fs.String("addr", "127.0.0.1:8443", "transport listen address")
	obsAddr := fs.String("observatory-addr", "127.0.0.1:8080", "Observatory listen address")
	crlDir := fs.String("crl", "", "optional revocation directory")
	policySeconds := fs.Int("policy-seconds", 86400, "Observatory freshness policy in seconds")
	publicOnly := fs.Bool("public-only", false, "serve only public Observatory endpoints")
	operatorTokenEnv := fs.String("operator-token-env", "AIFT_OBSERVER_OPERATOR_TOKEN", "env var holding the operator bearer token")
	publicTokenEnv := fs.String("public-token-env", "AIFT_OBSERVER_PUBLIC_TOKEN", "env var holding the optional public bearer token")
	workspaceTokenEnv := fs.String("workspace-token-env", "AIFT_OBSERVER_WORKSPACE_TOKEN", "env var holding the optional workspace bearer token")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *storeDir == "" || *caDir == "" || *certPath == "" || *keyPath == "" {
		return fmt.Errorf("federation serve: --store, --ca, --cert and --key are required")
	}
	operatorToken := os.Getenv(*operatorTokenEnv)
	publicToken := os.Getenv(*publicTokenEnv)
	workspaceToken := os.Getenv(*workspaceTokenEnv)
	if !*publicOnly && operatorToken == "" {
		return fmt.Errorf("federation serve: set %s or use --public-only", *operatorTokenEnv)
	}

	ca, err := transport.LoadCA(*caDir)
	if err != nil {
		return err
	}
	serverCert, err := tls.LoadX509KeyPair(*certPath, *keyPath)
	if err != nil {
		return err
	}
	store, err := nervous.Open(*storeDir)
	if err != nil {
		return err
	}
	cfg := transport.Config{
		Store:         store,
		Addr:          *addr,
		CACert:        ca.Cert,
		Server:        serverCert,
		MaxFrameBytes: 512 << 10,
	}
	if *crlDir != "" {
		cfg.RevocationPath = filepath.Join(*crlDir, "revoked.json")
	}
	transportServer, err := transport.Listen(cfg)
	if err != nil {
		_ = store.Close()
		return err
	}
	observatoryServer, err := observatory.New(observatory.Config{
		Store:          store,
		Policy:         time.Duration(*policySeconds) * time.Second,
		PublicOnly:     *publicOnly,
		OperatorToken:  operatorToken,
		PublicToken:    publicToken,
		WorkspaceToken: workspaceToken,
	})
	if err != nil {
		_ = transportServer.Close()
		_ = store.Close()
		return err
	}
	httpServer := &http.Server{Addr: *obsAddr, Handler: observatoryServer.Handler(), ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 2)
	go func() {
		if err := transportServer.Serve(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()
	printJSON(map[string]string{
		"status":                  "listening",
		"transport_addr":          transportServer.Addr(),
		"observatory_addr":        *obsAddr,
		"store":                   *storeDir,
		"observatory_public_only": fmt.Sprint(*publicOnly),
	})
	select {
	case err := <-errCh:
		_ = httpServer.Shutdown(context.Background())
		_ = transportServer.Stop()
		_ = observatoryServer.Close()
		_ = store.Close()
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	_ = transportServer.Stop()
	_ = observatoryServer.Close()
	_ = store.Close()
	return nil
}
