package transport

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

const (
	defaultMaxFrameBytes = 512 << 10
	helloFrame           = "hello"
	helloOKFrame         = "hello_ok"
	subscribeFrame       = "subscribe"
	subscribeOKFrame     = "subscribe_ok"
	publishFrame         = "publish"
	publishOKFrame       = "publish_ok"
	deliverFrame         = "deliver"
	deliverOKFrame       = "deliver_ok"
	ackFrame             = "ack"
	ackOKFrame           = "ack_ok"
	nackFrame            = "nack"
	nackOKFrame          = "nack_ok"
	fetchFrame           = "fetch"
	fetchOKFrame         = "fetch_ok"
	errorFrame           = "error"
	byeFrame             = "bye"
)

// Frame is the length-prefixed, versioned wire message. The envelope and
// delivery payloads are the existing nervous schemas; only transport
// bookkeeping (type, authenticated node, sequence, error) is added.
type Frame struct {
	Type         string                `json:"type"`
	NodeID       string                `json:"node_id,omitempty"`
	Subscription *nervous.Subscription `json:"subscription,omitempty"`
	Envelope     *nervous.Envelope     `json:"envelope,omitempty"`
	Deliveries   []nervous.Delivery    `json:"deliveries,omitempty"`
	Stored       *nervous.Envelope     `json:"stored,omitempty"`
	Delivery     *nervous.Delivery     `json:"delivery,omitempty"`
	EventID      string                `json:"event_id,omitempty"`
	Limit        int                   `json:"limit,omitempty"`
	Digest       string                `json:"digest,omitempty"`
	Trust        *nervous.TrustResult  `json:"trust,omitempty"`
	Error        string                `json:"error,omitempty"`
	Seq          uint64                `json:"seq"`
}

// Config configures a nervous transport server. The server enforces mutual
// TLS against CACert (or, with PinnedIdentities, accepts only a single
// self-signed client certificate), requires the client certificate key to
// match the enrolled node key, and checks the revocation file per connection.
type Config struct {
	Addr     string
	StoreDir string
	CACert   *x509.Certificate
	// PinnedIdentities replaces CA chain verification with key pinning: the
	// client presents its node-local self-signed certificate and is accepted
	// only when its key id equals the key id registered for its node id.
	PinnedIdentities bool
	Server           tls.Certificate
	RevocationPath   string
	MaxFrameBytes    int
	// Store optionally supplies an already-open store. When nil, Listen opens
	// StoreDir and owns it; combined services share one store instead.
	Store *nervous.Store
}

// Server serves authenticated publishing and delivery for one nervous store.
type Server struct {
	store       *nervous.Store
	ln          net.Listener
	maxFrame    int
	revocations string
	ownsStore   bool
}

// Listen opens the store and TLS listener. It fails if the store is already
// open or the certificates are unusable.
func Listen(cfg Config) (*Server, error) {
	if cfg.MaxFrameBytes == 0 {
		cfg.MaxFrameBytes = defaultMaxFrameBytes
	}
	ownsStore := cfg.Store == nil
	var store *nervous.Store
	var err error
	if ownsStore {
		store, err = nervous.Open(cfg.StoreDir)
		if err != nil {
			return nil, err
		}
	} else {
		store = cfg.Store
	}
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{cfg.Server},
		MinVersion:   tls.VersionTLS13,
	}
	switch {
	case cfg.PinnedIdentities:
		tlsConfig.ClientAuth = tls.RequireAnyClientCert
		tlsConfig.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			_, err := verifySelfSignedPeer(rawCerts, x509.ExtKeyUsageClientAuth, time.Now())
			return err
		}
	case cfg.CACert != nil:
		pool := x509.NewCertPool()
		pool.AddCert(cfg.CACert)
		tlsConfig.ClientAuth = tls.RequireAndVerifyClientCert
		tlsConfig.ClientCAs = pool
	default:
		if ownsStore {
			_ = store.Close()
		}
		return nil, fmt.Errorf("transport: server requires a CA certificate or pinned identities")
	}
	ln, err := tls.Listen("tcp", cfg.Addr, tlsConfig)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return &Server{store: store, ownsStore: ownsStore, ln: ln, maxFrame: cfg.MaxFrameBytes, revocations: cfg.RevocationPath}, nil
}

// Addr returns the listener address (useful when bound to port 0).
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Store returns the backing nervous store for inspection and verification.
func (s *Server) Store() *nervous.Store { return s.store }

// Stop closes the listener without closing an owned/external store.
func (s *Server) Stop() error { return s.ln.Close() }

// Close stops the listener and closes the store when this server owns it.
func (s *Server) Close() error {
	err := s.ln.Close()
	if s.ownsStore {
		if closeErr := s.store.Close(); err == nil {
			err = closeErr
		}
	}
	return err
}

// Serve accepts connections until the listener is closed.
func (s *Server) Serve() error {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return err
		}
		go s.handle(conn)
	}
}

type session struct {
	nodeID string
	seq    uint64
}

func (s *Server) handle(raw net.Conn) {
	defer raw.Close()
	tlsConn, ok := raw.(*tls.Conn)
	if !ok {
		return
	}
	if err := tlsConn.Handshake(); err != nil {
		return
	}
	state := tlsConn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return
	}
	cert := state.PeerCertificates[0]
	if s.revocations != "" {
		checker, err := LoadRevocations(s.revocations)
		if err != nil {
			_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "revocation list unavailable"})
			return
		}
		if checker.Revoked(cert) {
			_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "node certificate revoked"})
			return
		}
	}
	nodeID := cert.Subject.CommonName
	node, exists := s.store.Node(nodeID)
	if !exists || node.Status != "active" {
		_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "unknown or revoked node"})
		return
	}
	// The current key, or the previous key during a signed rotation overlap.
	if !node.AcceptsKey(KeyIDForCertificate(cert), time.Now().UTC()) {
		_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "certificate key does not match enrolled node key"})
		return
	}

	sess := &session{nodeID: nodeID}
	for {
		frame, err := readFrame(tlsConn, s.maxFrame)
		if err != nil {
			return
		}
		sess.seq++
		if frame.Seq != sess.seq {
			_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "replay or out-of-order frame"})
			return
		}
		switch frame.Type {
		case helloFrame:
			if frame.NodeID != nodeID {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "hello node mismatch"})
				return
			}
			_ = writeFrame(tlsConn, Frame{Type: helloOKFrame, NodeID: nodeID, Seq: sess.seq})
		case subscribeFrame:
			if frame.Subscription == nil {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "subscribe requires a subscription"})
				return
			}
			if frame.Subscription.ID != nodeID {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "subscription id must match authenticated node"})
				return
			}
			if _, err := s.store.Subscribe(*frame.Subscription, time.Now().UTC()); err != nil {
				if existing, getErr := s.store.Subscription(nodeID); getErr == nil {
					_ = writeFrame(tlsConn, Frame{Type: subscribeOKFrame, Subscription: &existing, Seq: sess.seq})
					continue
				}
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: err.Error()})
				continue
			}
			stored, _ := s.store.Subscription(nodeID)
			_ = writeFrame(tlsConn, Frame{Type: subscribeOKFrame, Subscription: &stored, Seq: sess.seq})
		case publishFrame:
			if frame.Envelope == nil {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "publish requires an envelope"})
				return
			}
			if frame.Envelope.Source != nodeID {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "envelope source does not authenticate the connection"})
				return
			}
			if frame.Envelope.Contract == nervous.TrustContract {
				// Signed trust statements are verified against this node's
				// own registry and applied before the envelope is stored.
				stored, result, err := s.store.PublishTrust(*frame.Envelope, time.Now().UTC())
				if err != nil {
					_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: err.Error()})
					continue
				}
				_ = writeFrame(tlsConn, Frame{Type: publishOKFrame, Stored: stored, Trust: result, Seq: sess.seq})
				continue
			}
			stored, err := s.store.Publish(*frame.Envelope, time.Now().UTC())
			if err != nil {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: err.Error()})
				continue
			}
			_ = writeFrame(tlsConn, Frame{Type: publishOKFrame, Stored: stored, Seq: sess.seq})
		case deliverFrame:
			limit := frame.Limit
			if limit <= 0 {
				limit = 100
			}
			deliveries, err := s.store.Deliver(nodeID, limit, time.Now().UTC())
			if err != nil {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: err.Error()})
				continue
			}
			_ = writeFrame(tlsConn, Frame{Type: deliverOKFrame, Deliveries: deliveries, Seq: sess.seq})
		case ackFrame:
			if err := s.store.Ack(nodeID, frame.EventID, time.Now().UTC()); err != nil {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: err.Error()})
				continue
			}
			_ = writeFrame(tlsConn, Frame{Type: ackOKFrame, Seq: sess.seq})
		case fetchFrame:
			envelope, digest, err := s.store.FetchForSubscriber(nodeID, frame.EventID)
			if err != nil {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: err.Error()})
				continue
			}
			_ = writeFrame(tlsConn, Frame{Type: fetchOKFrame, Envelope: envelope, Digest: digest, Seq: sess.seq})
		case nackFrame:
			delivery, err := s.store.Nack(nodeID, frame.EventID, frame.Error, time.Now().UTC())
			if err != nil {
				_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: err.Error()})
				continue
			}
			_ = writeFrame(tlsConn, Frame{Type: nackOKFrame, Delivery: delivery, Seq: sess.seq})
		case byeFrame:
			return
		default:
			_ = writeFrame(tlsConn, Frame{Type: errorFrame, Error: "unknown frame type"})
			return
		}
	}
}

// ClientConfig configures an authenticated client connection.
type ClientConfig struct {
	Addr          string
	CACert        *x509.Certificate
	Certificate   tls.Certificate
	ServerName    string
	MaxFrameBytes int
	// PinnedKeyID pins the server to an exact public key id. Without CACert
	// the server must present a single self-signed certificate (pinned
	// identities); with CACert the pin is checked in addition to the chain.
	PinnedKeyID string
}

// Client is an authenticated session to a transport server.
type Client struct {
	conn     *tls.Conn
	writer   *bufio.Writer
	nodeID   string
	seq      uint64
	maxFrame int
	mu       sync.Mutex
	closed   bool
}

// Dial performs a mutual-TLS handshake and the transport hello.
func Dial(cfg ClientConfig, nodeID string) (*Client, error) {
	if cfg.MaxFrameBytes == 0 {
		cfg.MaxFrameBytes = defaultMaxFrameBytes
	}
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{cfg.Certificate},
		ServerName:   cfg.ServerName,
		MinVersion:   tls.VersionTLS13,
	}
	switch {
	case cfg.CACert != nil:
		pool := x509.NewCertPool()
		pool.AddCert(cfg.CACert)
		tlsConfig.RootCAs = pool
		if cfg.PinnedKeyID != "" {
			tlsConfig.VerifyPeerCertificate = pinnedServerVerifier(cfg.PinnedKeyID, false)
		}
	case cfg.PinnedKeyID != "":
		// Chain verification is replaced, not skipped: the callback below
		// requires a valid self-signed certificate whose key id equals the pin.
		tlsConfig.InsecureSkipVerify = true
		tlsConfig.VerifyPeerCertificate = pinnedServerVerifier(cfg.PinnedKeyID, true)
	default:
		return nil, ErrPinnedKeyRequired
	}
	conn, err := tls.Dial("tcp", cfg.Addr, tlsConfig)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, writer: bufio.NewWriter(conn), nodeID: nodeID, maxFrame: cfg.MaxFrameBytes}
	if err := c.send(Frame{Type: helloFrame, NodeID: nodeID, Seq: 1}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	resp, err := c.read()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if resp.Type != helloOKFrame || resp.Error != "" {
		_ = conn.Close()
		return nil, fmt.Errorf("transport: handshake failed: %s", resp.Error)
	}
	c.seq = 1 // hello consumed sequence 1
	return c, nil
}

// Close closes the session.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	_ = writeFrame(c.writer, Frame{Type: byeFrame, Seq: c.seq + 1})
	_ = c.writer.Flush()
	return c.conn.Close()
}

func (c *Client) send(frame Frame) error {
	if err := writeFrame(c.writer, frame); err != nil {
		return err
	}
	return c.writer.Flush()
}

func (c *Client) read() (Frame, error) {
	return readFrame(c.conn, c.maxFrame)
}

func (c *Client) reply(expected string) (Frame, error) {
	frame, err := c.read()
	if err != nil {
		return frame, err
	}
	if frame.Error != "" {
		return frame, fmt.Errorf("transport: %s", frame.Error)
	}
	if expected != "" && frame.Type != expected {
		return frame, fmt.Errorf("transport: unexpected frame %q", frame.Type)
	}
	return frame, nil
}

// Publish sends an envelope authenticated by this connection's node. The
// envelope source must equal the authenticated node id.
func (c *Client) Publish(envelope *nervous.Envelope) (*nervous.Envelope, error) {
	stored, _, err := c.PublishDetailed(envelope)
	return stored, err
}

// PublishDetailed publishes and also returns the server's trust result when
// the envelope carried signed trust statements (nil otherwise).
func (c *Client) PublishDetailed(envelope *nervous.Envelope) (*nervous.Envelope, *nervous.TrustResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, nil, io.EOF
	}
	c.seq++
	if err := c.send(Frame{Type: publishFrame, Envelope: envelope, Seq: c.seq}); err != nil {
		return nil, nil, err
	}
	resp, err := c.reply(publishOKFrame)
	if err != nil {
		return nil, nil, err
	}
	return resp.Stored, resp.Trust, nil
}

// Subscribe registers the node's own subscriber with scopes.
func (c *Client) Subscribe(subscription nervous.Subscription) (*nervous.Subscription, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, io.EOF
	}
	subscription.ID = c.nodeID
	c.seq++
	if err := c.send(Frame{Type: subscribeFrame, Subscription: &subscription, Seq: c.seq}); err != nil {
		return nil, err
	}
	resp, err := c.reply(subscribeOKFrame)
	if err != nil {
		return nil, err
	}
	return resp.Subscription, nil
}

// Deliver returns due deliveries for the authenticated node.
func (c *Client) Deliver(limit int) ([]nervous.Delivery, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, io.EOF
	}
	c.seq++
	if err := c.send(Frame{Type: deliverFrame, Limit: limit, Seq: c.seq}); err != nil {
		return nil, err
	}
	resp, err := c.reply(deliverOKFrame)
	if err != nil {
		return nil, err
	}
	return resp.Deliveries, nil
}

// Ack acknowledges a delivery for the authenticated node.
func (c *Client) Ack(eventID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return io.EOF
	}
	c.seq++
	if err := c.send(Frame{Type: ackFrame, EventID: eventID, Seq: c.seq}); err != nil {
		return err
	}
	_, err := c.reply(ackOKFrame)
	return err
}

// Nack schedules a retry or dead-letters a delivery.
func (c *Client) Nack(eventID, reason string) (*nervous.Delivery, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, io.EOF
	}
	c.seq++
	if err := c.send(Frame{Type: nackFrame, EventID: eventID, Error: reason, Seq: c.seq}); err != nil {
		return nil, err
	}
	resp, err := c.reply(nackOKFrame)
	if err != nil {
		return nil, err
	}
	return resp.Delivery, nil
}

// Fetch returns the content of an event routed to the authenticated node.
// The server releases content only to a subscriber the event was routed to;
// the client recomputes the content digest and rejects any mismatch.
func (c *Client) Fetch(eventID string) (*nervous.Envelope, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, "", io.EOF
	}
	c.seq++
	if err := c.send(Frame{Type: fetchFrame, EventID: eventID, Seq: c.seq}); err != nil {
		return nil, "", err
	}
	resp, err := c.reply(fetchOKFrame)
	if err != nil {
		return nil, "", err
	}
	if resp.Envelope == nil || resp.Envelope.ID != eventID {
		return nil, "", fmt.Errorf("transport: fetch returned a different event")
	}
	if got := nervous.ContentDigest(*resp.Envelope); got != resp.Digest {
		return nil, "", fmt.Errorf("transport: content digest mismatch for %s: computed %s, server %s", eventID, got, resp.Digest)
	}
	return resp.Envelope, resp.Digest, nil
}

func writeFrame(w io.Writer, frame Frame) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(data)))
	if _, err := w.Write(length[:]); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func readFrame(r io.Reader, maxBytes int) (Frame, error) {
	var length [4]byte
	if _, err := io.ReadFull(r, length[:]); err != nil {
		return Frame{}, err
	}
	size := binary.BigEndian.Uint32(length[:])
	if size == 0 || size > uint32(maxBytes) {
		return Frame{}, fmt.Errorf("transport: frame size %d exceeds limit %d", size, maxBytes)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return Frame{}, err
	}
	var frame Frame
	if err := json.Unmarshal(payload, &frame); err != nil {
		return Frame{}, fmt.Errorf("transport: decode frame: %w", err)
	}
	return frame, nil
}
