// Package controller implements the Neko Controller protocol-v1 service client.
package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

const MaxMessageSize = 4096
const ProtocolVersion = 1

type Health string

const (
	Unknown     Health = "UNKNOWN"
	Starting    Health = "STARTING"
	Healthy     Health = "HEALTHY"
	Degraded    Health = "DEGRADED"
	Unreachable Health = "UNREACHABLE"
	Failed      Health = "FAILED"
	Recovering  Health = "RECOVERING"
	Stopping    Health = "STOPPING"
	Stopped     Health = "STOPPED"
)

type Config struct {
	Address, ServerName, CAFile, CertificateFile, PrivateKeyFile, Version string
	HeartbeatInterval, DialTimeout                                        time.Duration
	Health                                                                func() Health
}
type Client struct {
	cfg       Config
	tlsConfig *tls.Config
	started   time.Time
	session   string
	writeMu   sync.Mutex
}

func New(cfg Config) (*Client, error) {
	if cfg.Address == "" || cfg.ServerName == "" || cfg.CAFile == "" || cfg.CertificateFile == "" || cfg.PrivateKeyFile == "" || cfg.Version == "" || len(cfg.Version) > 63 || cfg.Health == nil {
		return nil, errors.New("controller client configuration is incomplete")
	}
	if cfg.HeartbeatInterval < time.Second || cfg.HeartbeatInterval > time.Minute {
		return nil, errors.New("controller heartbeat interval is invalid")
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 5 * time.Second
	}
	pem, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, errors.New("controller trust bundle cannot be read")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("controller trust bundle is invalid")
	}
	cert, err := tls.LoadX509KeyPair(cfg.CertificateFile, cfg.PrivateKeyFile)
	if err != nil {
		return nil, errors.New("controller client identity cannot be loaded")
	}
	if len(cert.Certificate) == 0 {
		return nil, errors.New("controller client certificate is empty")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err == nil && (time.Now().Before(leaf.NotBefore) || !time.Now().Before(leaf.NotAfter)) {
		return nil, errors.New("controller client certificate is outside its validity period")
	}
	if err != nil {
		return nil, errors.New("controller client certificate is invalid")
	}
	found := len(leaf.DNSNames) == 1 && leaf.DNSNames[0] == "neko-tori"
	if !found {
		return nil, errors.New("controller client certificate identity is not neko-tori")
	}
	return &Client{cfg: cfg, started: time.Now(), tlsConfig: &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert}, ServerName: cfg.ServerName, VerifyConnection: func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("controller server certificate is missing")
		}
		if len(state.PeerCertificates[0].DNSNames) == 1 && state.PeerCertificates[0].DNSNames[0] == cfg.ServerName && !strings.Contains(cfg.ServerName, "*") {
			return nil
		}
		return errors.New("controller server identity does not match configured DNS SAN")
	}}}, nil
}

// Run reconnects with bounded exponential delay, preserving sequence and session
// across network reconnects. A process restart creates a new random session.
func (c *Client) Run(ctx context.Context) error {
	if c == nil || ctx == nil {
		return errors.New("controller client and context are required")
	}
	var random [31]byte
	if _, e := rand.Read(random[:]); e != nil {
		return errors.New("controller session generation failed")
	}
	c.session = hex.EncodeToString(random[:])
	backoff := time.Second
	for ctx.Err() == nil {
		dctx, cancel := context.WithTimeout(ctx, c.cfg.DialTimeout)
		raw, e := (&net.Dialer{}).DialContext(dctx, "tcp", c.cfg.Address)
		cancel()
		if e == nil {
			tlsConn := tls.Client(raw, c.tlsConfig.Clone())
			_ = tlsConn.SetDeadline(time.Now().Add(c.cfg.DialTimeout))
			e = tlsConn.HandshakeContext(ctx)
			if e == nil {
				_ = tlsConn.SetDeadline(time.Time{})
				e = c.connected(ctx, tlsConn)
			}
			_ = tlsConn.Close()
		}
		if ctx.Err() != nil {
			return nil
		}
		delay := backoff
		var j [8]byte
		if _, e = rand.Read(j[:]); e == nil && delay > 4 {
			delay = delay*3/4 + time.Duration(binary.BigEndian.Uint64(j[:])%uint64(delay/2))
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !t.Stop() {
				<-t.C
			}
			return nil
		case <-t.C:
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
	return nil
}

type heartbeat struct {
	ProtocolVersion uint   `json:"protocol_version"`
	Type            string `json:"type"`
	ServiceID       string `json:"service_id"`
	CorrelationID   string `json:"correlation_id"`
	SessionID       string `json:"session_id"`
	Sequence        uint64 `json:"sequence"`
	UptimeMS        uint64 `json:"uptime_ms"`
	Health          Health `json:"health"`
	Version         string `json:"version"`
}
type message struct {
	ProtocolVersion uint   `json:"protocol_version"`
	Type            string `json:"type"`
	ServiceID       string `json:"service_id"`
	CorrelationID   string `json:"correlation_id"`
	Health          Health `json:"health,omitempty"`
	ErrorCode       string `json:"error_code,omitempty"`
}

func (c *Client) connected(ctx context.Context, conn net.Conn) error {
	var seq uint64
	ticker := time.NewTicker(c.cfg.HeartbeatInterval)
	defer ticker.Stop()
	if err := c.sendHeartbeat(conn, &seq); err != nil {
		return err
	}
	cancelClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer cancelClose()
	for {
		var header [4]byte
		if err := c.readExact(ctx, conn, ticker, &seq, header[:]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(header[:])
		if n == 0 || n > MaxMessageSize {
			return errors.New("invalid controller frame size")
		}
		body := make([]byte, int(n))
		if err := c.readExact(ctx, conn, ticker, &seq, body); err != nil {
			return err
		}
		m, err := parseInbound(body)
		if err != nil {
			return err
		}
		switch m.Type {
		case "health_request":
			if err = c.sendHealth(conn, m.CorrelationID); err != nil {
				return err
			}
		case "protocol_error":
			return errors.New("controller rejected protocol message")
		default:
			return errors.New("unsupported controller message")
		}
	}
}

// readExact preserves bytes already received when a deadline expires midway
// through a frame; heartbeat timers do not reset framing state.
func (c *Client) readExact(ctx context.Context, conn net.Conn, ticker *time.Ticker, seq *uint64, out []byte) error {
	offset := 0
	for offset < len(out) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_ = conn.SetReadDeadline(time.Now().Add(c.cfg.HeartbeatInterval))
		n, err := conn.Read(out[offset:])
		offset += n
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					if e := c.sendHeartbeat(conn, seq); e != nil {
						return e
					}
					continue
				}
			}
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
	}
	return nil
}
func parseInbound(data []byte) (message, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return message{}, errors.New("invalid controller object")
	}
	seen := make(map[string]bool, 8)
	for dec.More() {
		keyToken, e := dec.Token()
		if e != nil {
			return message{}, e
		}
		key, ok := keyToken.(string)
		if !ok || seen[key] {
			return message{}, errors.New("duplicate controller field")
		}
		seen[key] = true
		switch key {
		case "protocol_version", "type", "service_id", "correlation_id", "error_code":
		default:
			return message{}, errors.New("unknown controller field")
		}
		var raw json.RawMessage
		if e = dec.Decode(&raw); e != nil {
			return message{}, e
		}
	}
	if _, err = dec.Token(); err != nil {
		return message{}, err
	}
	var trailing any
	if err = dec.Decode(&trailing); err != io.EOF {
		return message{}, errors.New("trailing controller data")
	}
	for _, key := range []string{"protocol_version", "type", "service_id", "correlation_id"} {
		if !seen[key] {
			return message{}, errors.New("missing controller field")
		}
	}
	var m message
	if err = json.Unmarshal(data, &m); err != nil {
		return message{}, err
	}
	if m.ProtocolVersion != ProtocolVersion || m.ServiceID != "neko-tori" || m.CorrelationID == "" || len(m.CorrelationID) > 63 {
		return message{}, errors.New("invalid controller message identity")
	}
	for i := 0; i < len(m.CorrelationID); i++ {
		if m.CorrelationID[i] < 0x20 || m.CorrelationID[i] > 0x7e {
			return message{}, errors.New("invalid controller correlation ID")
		}
	}
	if m.Type == "health_request" && seen["error_code"] {
		return message{}, errors.New("invalid health request fields")
	}
	if m.Type == "protocol_error" && !seen["error_code"] {
		return message{}, errors.New("missing protocol error code")
	}
	if m.Type != "health_request" && m.Type != "protocol_error" {
		return message{}, errors.New("unsupported controller message type")
	}
	return m, nil
}
func (c *Client) sendHeartbeat(conn net.Conn, seq *uint64) error {
	if *seq == ^uint64(0) {
		return errors.New("heartbeat sequence exhausted")
	}
	*seq++
	id, e := newID()
	if e != nil {
		return e
	}
	h := c.cfg.Health()
	if !validHealth(h) {
		h = Unknown
	}
	m := heartbeat{1, "heartbeat", "neko-tori", id, c.session, *seq, uint64(time.Since(c.started) / time.Millisecond), h, c.cfg.Version}
	return c.write(conn, m)
}
func (c *Client) sendHealth(conn net.Conn, id string) error {
	h := c.cfg.Health()
	if !validHealth(h) {
		h = Unknown
	}
	return c.write(conn, message{1, "health_response", "neko-tori", id, h, ""})
}
func (c *Client) write(conn net.Conn, v any) error {
	b, e := json.Marshal(v)
	if e != nil || len(b) == 0 || len(b) > MaxMessageSize {
		return errors.New("controller message encoding failed")
	}
	var f [MaxMessageSize + 4]byte
	binary.BigEndian.PutUint32(f[:4], uint32(len(b)))
	copy(f[4:], b)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	for p := 0; p < len(b)+4; {
		n, err := conn.Write(f[p : len(b)+4])
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p += n
	}
	return nil
}
func newID() (string, error) {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return hex.EncodeToString(b[:]), nil
}
func validHealth(h Health) bool {
	switch h {
	case Unknown, Starting, Healthy, Degraded, Unreachable, Failed, Recovering, Stopping, Stopped:
		return true
	}
	return false
}
