package main

import (
	"bytes"
	"crypto"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/transport"
)

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// runTransportKeygen generates a node-local key and self-signed identity.
// Only public material is printed: the node id, certificate path and key id.
func runTransportKeygen(args []string) error {
	fs := flag.NewFlagSet("transport keygen", flag.ContinueOnError)
	nodeID := fs.String("node", "", "node id (common name)")
	outDir := fs.String("out", "", "node credential directory (private key stays here, 0600)")
	ttl := fs.Duration("ttl", 24*time.Hour, "certificate lifetime")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *nodeID == "" || *outDir == "" {
		return fmt.Errorf("keygen: --node and --out are required")
	}
	cert, err := transport.GenerateIdentity(*outDir, *nodeID, *ttl)
	if err != nil {
		return err
	}
	return printJSON(map[string]string{
		"node_id":     *nodeID,
		"certificate": filepath.Join(*outDir, *nodeID+".crt"),
		"key":         filepath.Join(*outDir, *nodeID+".key"),
		"key_id":      transport.KeyIDForCertificate(cert),
		"not_after":   cert.NotAfter.Format(time.RFC3339),
		"trust":       "pinned",
	})
}

// runTransportDial opens one authenticated session as this node and performs
// one action. Exactly the node's own certificate and key are used; the server
// is authenticated by CA chain and/or an exact pinned key id.
func runTransportDial(args []string) error {
	fs := flag.NewFlagSet("transport dial", flag.ContinueOnError)
	addr := fs.String("addr", "", "server address")
	nodeID := fs.String("node", "", "this node's id")
	certPath := fs.String("cert", "", "this node's certificate PEM")
	keyPath := fs.String("key", "", "this node's private key PEM")
	peerKeyID := fs.String("peer-key-id", "", "pinned server key id (64 hex)")
	caDir := fs.String("ca", "", "optional CA directory (CA trust mode)")
	serverName := fs.String("server-name", "", "server name for CA trust mode")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if *addr == "" || *nodeID == "" || *certPath == "" || *keyPath == "" || len(rest) == 0 {
		return fmt.Errorf("dial: --addr, --node, --cert, --key and an action are required")
	}
	cert, err := tls.LoadX509KeyPair(*certPath, *keyPath)
	if err != nil {
		return err
	}
	cfg := transport.ClientConfig{Addr: *addr, Certificate: cert, ServerName: *serverName, PinnedKeyID: *peerKeyID}
	if *caDir != "" {
		ca, err := transport.LoadCA(*caDir)
		if err != nil {
			return err
		}
		cfg.CACert = ca.Cert
	}
	client, err := transport.Dial(cfg, *nodeID)
	if err != nil {
		return err
	}
	defer client.Close()
	action, actionArgs := rest[0], rest[1:]
	afs := flag.NewFlagSet("transport dial "+action, flag.ContinueOnError)
	switch action {
	case "hello":
		return printJSON(map[string]string{"node_id": *nodeID, "status": "authenticated", "peer_key_id": *peerKeyID})
	case "publish":
		envelopePath := afs.String("envelope", "", "envelope JSON file")
		if err := afs.Parse(actionArgs); err != nil {
			return err
		}
		data, err := os.ReadFile(*envelopePath)
		if err != nil {
			return err
		}
		var envelope nervous.Envelope
		if err := json.Unmarshal(data, &envelope); err != nil {
			return fmt.Errorf("publish: decode envelope: %w", err)
		}
		stored, trust, err := client.PublishDetailed(&envelope)
		if err != nil {
			return err
		}
		out := map[string]any{"published": stored.ID, "source": stored.Source, "source_seq": stored.SourceSeq, "digest": nervous.ContentDigest(*stored)}
		if trust != nil {
			out["trust"] = trust
		}
		return printJSON(out)
	case "subscribe":
		var topics, visibilities stringList
		afs.Var(&topics, "topic", "topic pattern (repeatable)")
		afs.Var(&visibilities, "visibility", "visibility (repeatable)")
		maxPending := afs.Int("max-pending", 64, "mailbox bound")
		maxAttempts := afs.Int("max-attempts", 3, "delivery attempts")
		if err := afs.Parse(actionArgs); err != nil {
			return err
		}
		sub := nervous.Subscription{MaxPending: *maxPending, MaxAttempts: *maxAttempts, Topics: topics}
		for _, v := range visibilities {
			sub.Visibilities = append(sub.Visibilities, nervous.Visibility(v))
		}
		stored, err := client.Subscribe(sub)
		if err != nil {
			return err
		}
		return printJSON(stored)
	case "deliver":
		limit := afs.Int("limit", 100, "maximum deliveries")
		if err := afs.Parse(actionArgs); err != nil {
			return err
		}
		deliveries, err := client.Deliver(*limit)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"deliveries": deliveries})
	case "fetch":
		id := afs.String("id", "", "event id")
		if err := afs.Parse(actionArgs); err != nil {
			return err
		}
		envelope, digest, err := client.Fetch(*id)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"envelope": envelope, "digest": digest, "digest_verified": true})
	case "ack":
		id := afs.String("id", "", "event id")
		if err := afs.Parse(actionArgs); err != nil {
			return err
		}
		if err := client.Ack(*id); err != nil {
			return err
		}
		return printJSON(map[string]string{"acked": *id})
	case "receive":
		limit := afs.Int("limit", 100, "maximum deliveries")
		ack := afs.Bool("ack", false, "acknowledge each verified delivery")
		if err := afs.Parse(actionArgs); err != nil {
			return err
		}
		deliveries, err := client.Deliver(*limit)
		if err != nil {
			return err
		}
		received := []map[string]any{}
		refused := []map[string]any{}
		for _, d := range deliveries {
			envelope, digest, err := client.Fetch(d.EventID)
			if err != nil {
				// Routed but not released to this node (owner grant,
				// addressee or evidence rules): report, do not ack.
				if strings.Contains(err.Error(), "not authorized") {
					refused = append(refused, map[string]any{"event_id": d.EventID, "error": err.Error()})
					continue
				}
				return fmt.Errorf("receive %s: %w", d.EventID, err)
			}
			if *ack {
				if err := client.Ack(d.EventID); err != nil {
					return fmt.Errorf("receive ack %s: %w", d.EventID, err)
				}
			}
			received = append(received, map[string]any{"event_id": d.EventID, "digest": digest, "digest_verified": true, "acked": *ack, "envelope": envelope})
		}
		return printJSON(map[string]any{"node_id": *nodeID, "received": received, "refused": refused})
	default:
		return fmt.Errorf("dial: unknown action %q", action)
	}
}

// runTransportSign signs a trust statement with this node's own key. The
// private key is read from the node's directory and never leaves it; only the
// detached signature, public key and statement bytes are printed.
func runTransportSign(args []string) error {
	fs := flag.NewFlagSet("transport sign", flag.ContinueOnError)
	nodeID := fs.String("node", "", "signing node id")
	certPath := fs.String("cert", "", "node certificate PEM")
	keyPath := fs.String("key", "", "node private key PEM")
	kind := fs.String("kind", "", "announcement | introduction | rotation | revocation")
	statementPath := fs.String("statement", "", "trust statement JSON file")
	out := fs.String("out", "", "optional output file for the signed statement")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *nodeID == "" || *certPath == "" || *keyPath == "" || *kind == "" || *statementPath == "" {
		return fmt.Errorf("sign: --node, --cert, --key, --kind and --statement are required")
	}
	pair, err := tls.LoadX509KeyPair(*certPath, *keyPath)
	if err != nil {
		return err
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return fmt.Errorf("sign: private key cannot sign")
	}
	data, err := os.ReadFile(*statementPath)
	if err != nil {
		return err
	}
	var st nervous.TrustStatement
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return fmt.Errorf("sign: decode statement: %w", err)
	}
	signed, err := nervous.SignStatement(*kind, *nodeID, signer, st)
	if err != nil {
		return err
	}
	if *out != "" {
		encoded, err := json.MarshalIndent(signed, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, append(encoded, '\n'), 0o644); err != nil {
			return err
		}
	}
	return printJSON(signed)
}
