package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/transport"
)

const transportUsage = `Authenticated native transport operations.

Usage:
  aift transport ca --dir DIR
  aift transport enroll --ca DIR --node ID --out DIR [--ttl DURATION]
  aift transport revoke --cert PATH --crl DIR
  aift transport serve --store DIR --ca DIR --cert PATH --key PATH --addr ADDR [--crl DIR]
  aift transport keygen --node ID --out DIR [--ttl DURATION]
  aift transport serve --trust pinned --store DIR --cert PATH --key PATH --addr ADDR [--crl DIR]
  aift transport dial --addr ADDR --node ID --cert PATH --key PATH --peer-key-id HEX ACTION [flags]
      ACTION: hello | publish --envelope FILE | subscribe [--topic T]... [--visibility V]...
              | deliver | fetch --id ID | ack --id ID | receive [--limit N] [--ack]
  aift transport sign --node ID --cert PATH --key PATH --kind KIND --statement FILE [--out FILE]
      KIND: announcement | introduction | rotation | revocation

Pinned trust (no CA): each node runs "keygen" locally (its private key never
leaves its directory), exchanges only the printed key_id, and peers register it
with "aift nervous node register --key-id". Dialers pin the server key id.

Signed trust (H3): operators pin only the trust roots (nodes registered with the
"introducer" capability). New nodes are admitted when an envelope with contract
aift.trust.statement carries introductions signed by at least the local
"aift nervous trust-policy --introduction-threshold N" introducers. Rotations
(signed by old and new key), revocations and announcements travel the same way;
each receiving server verifies signatures against its own registry.

Enroll a node, register it with "aift nervous node register --key-id <fingerprint>",
then serve. Clients dial with the same CA and their enrolled certificate.
`

func runTransport(args []string) error {
	if len(args) == 0 {
		fmt.Print(transportUsage)
		return fmt.Errorf("transport: missing command")
	}
	switch args[0] {
	case "ca":
		fs := flag.NewFlagSet("transport ca", flag.ContinueOnError)
		dir := fs.String("dir", "federation-ca", "CA directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		ca, err := transport.CreateCA(*dir, "aift-federation-ca", 8760*time.Hour)
		if err != nil {
			return err
		}
		return printJSON(map[string]string{"ca_dir": *dir, "common_name": ca.Cert.Subject.CommonName, "not_after": ca.Cert.NotAfter.Format(time.RFC3339)})
	case "enroll":
		fs := flag.NewFlagSet("transport enroll", flag.ContinueOnError)
		caDir := fs.String("ca", "", "CA directory")
		nodeID := fs.String("node", "", "node id (common name)")
		outDir := fs.String("out", "", "output directory")
		ttl := fs.Duration("ttl", 24*time.Hour, "certificate lifetime")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *caDir == "" || *nodeID == "" || *outDir == "" {
			return fmt.Errorf("enroll: --ca, --node and --out are required")
		}
		ca, err := transport.LoadCA(*caDir)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(*outDir, 0755); err != nil {
			return err
		}
		certPath := filepath.Join(*outDir, *nodeID+".crt")
		keyPath := filepath.Join(*outDir, *nodeID+".key")
		cert, err := transport.Enroll(ca, *nodeID, certPath, keyPath, *ttl)
		if err != nil {
			return err
		}
		return printJSON(map[string]string{
			"node_id":     *nodeID,
			"certificate": certPath,
			"key":         keyPath,
			"key_id":      transport.KeyIDForCertificate(cert),
			"not_after":   cert.NotAfter.Format(time.RFC3339),
		})
	case "revoke":
		fs := flag.NewFlagSet("transport revoke", flag.ContinueOnError)
		certPath := fs.String("cert", "", "certificate to revoke")
		crlDir := fs.String("crl", "", "revocation directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *certPath == "" || *crlDir == "" {
			return fmt.Errorf("revoke: --cert and --crl are required")
		}
		certPEM, err := os.ReadFile(*certPath)
		if err != nil {
			return err
		}
		cert, err := transport.ParseCertificatePEM(certPEM)
		if err != nil {
			return err
		}
		path := filepath.Join(*crlDir, "revoked.json")
		if err := transport.Revoke(path, cert); err != nil {
			return err
		}
		return printJSON(map[string]string{"revoked_serial": fmt.Sprintf("%x", cert.SerialNumber), "revocation_file": path})
	case "keygen":
		return runTransportKeygen(args[1:])
	case "dial":
		return runTransportDial(args[1:])
	case "sign":
		return runTransportSign(args[1:])
	case "serve":
		fs := flag.NewFlagSet("transport serve", flag.ContinueOnError)
		trust := fs.String("trust", "ca", "client trust mode: ca or pinned")
		storeDir := fs.String("store", "", "nervous store directory")
		caDir := fs.String("ca", "", "CA directory")
		certPath := fs.String("cert", "", "server certificate PEM")
		keyPath := fs.String("key", "", "server private key PEM")
		addr := fs.String("addr", "127.0.0.1:8443", "listen address")
		crlDir := fs.String("crl", "", "optional revocation directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *storeDir == "" || *certPath == "" || *keyPath == "" {
			return fmt.Errorf("serve: --store, --cert and --key are required")
		}
		serverCert, err := tls.LoadX509KeyPair(*certPath, *keyPath)
		if err != nil {
			return err
		}
		cfg := transport.Config{
			Addr:          *addr,
			StoreDir:      *storeDir,
			Server:        serverCert,
			MaxFrameBytes: 512 << 10,
		}
		switch *trust {
		case "ca":
			if *caDir == "" {
				return fmt.Errorf("serve: --ca is required with --trust ca")
			}
			ca, err := transport.LoadCA(*caDir)
			if err != nil {
				return err
			}
			cfg.CACert = ca.Cert
		case "pinned":
			if *caDir != "" {
				return fmt.Errorf("serve: --ca is not used with --trust pinned")
			}
			cfg.PinnedIdentities = true
		default:
			return fmt.Errorf("serve: unknown --trust %q", *trust)
		}
		if *crlDir != "" {
			cfg.RevocationPath = filepath.Join(*crlDir, "revoked.json")
		}
		server, err := transport.Listen(cfg)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		errCh := make(chan error, 1)
		go func() { errCh <- server.Serve() }()
		printJSON(map[string]string{"status": "listening", "addr": server.Addr(), "store": *storeDir, "trust": *trust})
		select {
		case err := <-errCh:
			return err
		case <-ctx.Done():
		}
		return server.Close()
	default:
		return fmt.Errorf("transport: unknown command %q", args[0])
	}
}

var _ = strings.TrimSpace
