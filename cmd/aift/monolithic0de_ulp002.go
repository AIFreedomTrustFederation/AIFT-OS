package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nativerepo"
)

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// m0ULP002 implements the operator (owner) side of ULP-002. These commands
// need local access to the 0700 store directory; none of them is exposed over
// the network interface.
func m0ULP002(sub string, args []string) error {
	flags, pos := m0Flags(args)
	s, dir, err := m0Open(args)
	if err != nil {
		return err
	}
	action := ""
	if len(pos) > 0 {
		action = pos[0]
	}
	out := func(v map[string]any) error {
		v["module"], v["version"], v["protocol"] = "monolithic0de", monolithic0deVersion, monolithic0de.ULP002Protocol
		return printJSON(v)
	}
	switch sub + " " + action {
	case "issuer init":
		kid, pub, err := s.InitIssuer()
		if err != nil {
			return err
		}
		return out(map[string]any{"issuer": map[string]any{"keyId": kid, "publicKey": pub}, "storePath": dir})
	case "issuer show":
		kid, pub, err := s.IssuerPublicKey()
		if err != nil {
			return err
		}
		return out(map[string]any{"issuer": map[string]any{"keyId": kid, "publicKey": pub}})
	case "principal enroll", "principal approve":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		by, err := m0Need(flags, "by")
		if err != nil {
			return err
		}
		pub := flags["--public-key"]
		if f := flags["--public-key-file"]; f != "" {
			data, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			pub = strings.TrimSpace(string(data))
		}
		tokenHash := flags["--token-sha256"]
		if f := flags["--token-file"]; f != "" {
			data, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			tok := strings.TrimSpace(string(data))
			if len(tok) < 32 {
				return errors.New("bearer credential must be at least 32 characters")
			}
			tokenHash = monolithic0de.HashToken(tok)
		}
		kind := flags["--kind"]
		if kind == "" {
			kind = strings.SplitN(id, ":", 2)[0]
		}
		var p *monolithic0de.Principal
		if flags["--oauth-only"] == "true" {
			if pub != "" || tokenHash != "" {
				return errors.New("--oauth-only principals hold no direct credential")
			}
			p, err = s.EnrollOAuthPrincipal(id, kind, flags["--display-name"], by)
		} else {
			p, err = s.EnrollPrincipal(id, kind, flags["--display-name"], pub, tokenHash, by)
		}
		if err != nil {
			return err
		}
		return out(map[string]any{"principal": p.Public()})
	case "principal list":
		ps, err := s.Principals()
		if err != nil {
			return err
		}
		return out(map[string]any{"principals": ps})
	case "principal revoke":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		by, err := m0Need(flags, "by")
		if err != nil {
			return err
		}
		n, err := s.RevokePrincipal(id, by, flags["--reason"])
		if err != nil {
			return err
		}
		return out(map[string]any{"revokedPrincipal": id, "revokedLeases": n})
	case "delegation grant":
		principal, err := m0Need(flags, "principal")
		if err != nil {
			return err
		}
		by, err := m0Need(flags, "by")
		if err != nil {
			return err
		}
		ml, err := m0Duration(flags, "max-lifetime", 0)
		if err != nil {
			return err
		}
		depth, err := m0Int(flags, "max-child-depth", 0)
		if err != nil {
			return err
		}
		d, rc, err := s.GrantDelegation(principal, splitList(flags["--scope"]), splitList(flags["--ops"]), ml, depth, by, flags["--authority"])
		if err != nil {
			return err
		}
		return out(map[string]any{"delegation": d, "receipt": rc})
	case "delegation list":
		ds, err := s.Delegations(flags["--principal"])
		if err != nil {
			return err
		}
		return out(map[string]any{"delegations": ds})
	case "delegation revoke":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		by, err := m0Need(flags, "by")
		if err != nil {
			return err
		}
		n, err := s.RevokeDelegation(id, by, flags["--reason"])
		if err != nil {
			return err
		}
		return out(map[string]any{"revokedDelegation": id, "revokedLeases": n})
	case "oauth pending":
		rs, err := s.PendingAuthorizations()
		if err != nil {
			return err
		}
		return out(map[string]any{"pending": rs})
	case "oauth approve":
		id, err := m0Need(flags, "request")
		if err != nil {
			return err
		}
		principal, err := m0Need(flags, "principal")
		if err != nil {
			return err
		}
		by, err := m0Need(flags, "by")
		if err != nil {
			return err
		}
		g, rc, err := s.ApproveAuthorization(id, principal, by)
		if err != nil {
			return err
		}
		return out(map[string]any{"grant": g, "receipt": rc})
	case "oauth deny":
		id, err := m0Need(flags, "request")
		if err != nil {
			return err
		}
		by, err := m0Need(flags, "by")
		if err != nil {
			return err
		}
		if err := s.DenyAuthorization(id, by); err != nil {
			return err
		}
		return out(map[string]any{"denied": id})
	case "oauth grants":
		gs, err := s.OAuthGrants()
		if err != nil {
			return err
		}
		return out(map[string]any{"grants": gs})
	case "oauth revoke-grant":
		id, err := m0Need(flags, "id")
		if err != nil {
			return err
		}
		by, err := m0Need(flags, "by")
		if err != nil {
			return err
		}
		n, err := s.RevokeOAuthGrant(id, by, flags["--reason"])
		if err != nil {
			return err
		}
		return out(map[string]any{"revokedGrant": id, "revokedTokens": n})
	case "oauth clients":
		cs, err := s.OAuthClients()
		if err != nil {
			return err
		}
		return out(map[string]any{"clients": cs})
	case "oauth client-add":
		id, err := m0Need(flags, "client-id")
		if err != nil {
			return err
		}
		c, err := s.RegisterOAuthClient(id, flags["--name"], splitList(flags["--redirect-uri"]), "predefined", false)
		if err != nil {
			return err
		}
		return out(map[string]any{"client": c})
	case "index ":
		recs, err := s.LivingIndex("")
		if err != nil {
			return err
		}
		st, _ := s.Status()
		return out(map[string]any{"auditHead": st.AuditHead, "records": recs})
	case "serve ":
		return m0Serve(s, flags)
	}
	return fmt.Errorf("unknown command: monolithic0de %s %s (see: aift monolithic0de help)", sub, action)
}

func m0Serve(s *monolithic0de.Store, flags map[string]string) error {
	addr := flags["--addr"]
	if addr == "" {
		addr = "127.0.0.1:8790"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	certFile, keyFile := flags["--tls-cert"], flags["--tls-key"]
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if !loopback && (certFile == "" || keyFile == "") {
		return errors.New("refusing to serve credentials over plaintext on a non-loopback address: supply --tls-cert and --tls-key, or bind 127.0.0.1 behind an authenticated TLS gateway")
	}
	if _, _, err := s.IssuerPublicKey(); err != nil {
		return fmt.Errorf("%w: run 'aift monolithic0de issuer init' as the operator first", err)
	}
	opts := monolithic0de.HTTPOptions{Version: monolithic0deVersion, PublicBaseURL: strings.TrimRight(flags["--public-base-url"], "/"),
		OAuthAuthorizationServers: splitList(flags["--oauth-authorization-server"]),
		EnableOAuth:               flags["--oauth"] == "true", AllowLoopbackCIMD: flags["--oauth-allow-loopback-cimd"] == "true"}
	if rf := flags["--repo-registry"]; rf != "" {
		raw, err := os.ReadFile(rf)
		if err != nil {
			return fmt.Errorf("read repository registry: %w", err)
		}
		reg, err := nativerepo.LoadRegistry(string(raw))
		if err != nil {
			return err
		}
		opts.Repos = reg
	}
	if opts.EnableOAuth || opts.AllowLoopbackCIMD {
		if opts.PublicBaseURL == "" {
			return errors.New("--oauth requires --public-base-url (the issuer and resource URL)")
		}
		base, err := url.Parse(opts.PublicBaseURL)
		if err != nil || base.Host == "" || base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
			return errors.New("--public-base-url must be an origin such as https://ulp.example.org")
		}
		if base.Scheme != "https" && !(base.Scheme == "http" && monolithic0de.IsLoopbackURL(base)) {
			return errors.New("the OAuth issuer must be https (http only for a loopback issuer)")
		}
		if opts.AllowLoopbackCIMD && !monolithic0de.IsLoopbackURL(base) {
			return errors.New("--oauth-allow-loopback-cimd is only permitted for a loopback issuer (local emulation)")
		}
	}
	h := monolithic0de.NewHTTPHandler(s, opts)
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "monolithic0de ULP-002 interface listening on %s (testClock=%v)\n", ln.Addr(), monolithic0de.TestClockBuild)
	if certFile != "" {
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		return srv.ServeTLS(ln, certFile, keyFile)
	}
	return srv.Serve(ln)
}
