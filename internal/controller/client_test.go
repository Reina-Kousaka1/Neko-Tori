package controller

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"
)

func readFrame(t *testing.T, c net.Conn) map[string]any {
	t.Helper()
	var h [4]byte
	if _, e := io.ReadFull(c, h[:]); e != nil {
		t.Fatal(e)
	}
	n := binary.BigEndian.Uint32(h[:])
	if n == 0 || n > MaxMessageSize {
		t.Fatalf("bad frame size %d", n)
	}
	b := make([]byte, n)
	if _, e := io.ReadFull(c, b); e != nil {
		t.Fatal(e)
	}
	var v map[string]any
	if e := json.Unmarshal(b, &v); e != nil {
		t.Fatal(e)
	}
	return v
}
func writeFrame(t *testing.T, c net.Conn, v any) {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(b)))
	if _, e = c.Write(h[:]); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Write(b); e != nil {
		t.Fatal(e)
	}
}

func TestProtocolV1HeartbeatAndHealthProbe(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	defer serverSide.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Client{cfg: Config{Version: "test", HeartbeatInterval: time.Second, Health: func() Health { return Healthy }}, started: time.Now(), session: "0123456789abcdef0123456789abcdef"}
	done := make(chan error, 1)
	go func() { done <- c.connected(ctx, clientSide) }()
	hb := readFrame(t, serverSide)
	if hb["type"] != "heartbeat" || hb["service_id"] != "neko-tori" || hb["protocol_version"] != float64(1) || hb["sequence"] != float64(1) || hb["session_id"] != c.session || hb["health"] != "HEALTHY" {
		t.Fatalf("unexpected heartbeat: %#v", hb)
	}
	writeFrame(t, serverSide, map[string]any{"protocol_version": 1, "type": "health_request", "service_id": "neko-tori", "correlation_id": "probe-1"})
	response := readFrame(t, serverSide)
	if response["type"] != "health_response" || response["service_id"] != "neko-tori" || response["correlation_id"] != "probe-1" || response["health"] != "HEALTHY" {
		t.Fatalf("unexpected health response: %#v", response)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("controller client did not stop after cancellation")
	}
}

func TestParseInboundStrictFieldsAndDuplicateKeys(t *testing.T) {
	good := []byte(`{"protocol_version":1,"type":"health_request","service_id":"neko-tori","correlation_id":"probe"}`)
	if _, err := parseInbound(good); err != nil {
		t.Fatalf("valid health request rejected: %v", err)
	}
	bad := [][]byte{
		[]byte(`{"protocol_version":1,"type":"health_request","service_id":"neko-tori","correlation_id":"probe","correlation_id":"other"}`),
		[]byte(`{"protocol_version":1,"type":"health_request","service_id":"neko-tori","correlation_id":"probe","unexpected":true}`),
		[]byte(`{"protocol_version":1,"type":"health_request","service_id":"neko-tori"}`),
		[]byte(`{"protocol_version":1,"type":"health_request","service_id":"midnight-neko","correlation_id":"probe"}`),
	}
	for _, input := range bad {
		if _, err := parseInbound(input); err == nil {
			t.Fatalf("invalid controller message accepted: %s", input)
		}
	}
}

func TestFragmentedHeaderSurvivesHeartbeatTimeout(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	defer serverSide.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Client{cfg: Config{Version: "test", HeartbeatInterval: time.Second, Health: func() Health { return Healthy }}, started: time.Now(), session: "0123456789abcdef0123456789abcdef"}
	done := make(chan error, 1)
	go func() { done <- c.connected(ctx, clientSide) }()
	if h := readFrame(t, serverSide); h["type"] != "heartbeat" {
		t.Fatalf("unexpected first heartbeat: %#v", h)
	}
	payload := []byte(`{"protocol_version":1,"type":"health_request","service_id":"neko-tori","correlation_id":"split"}`)
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	if _, e := serverSide.Write(header[:2]); e != nil {
		t.Fatal(e)
	}
	if h := readFrame(t, serverSide); h["type"] != "heartbeat" {
		t.Fatalf("expected periodic heartbeat during partial frame: %#v", h)
	}
	if _, e := serverSide.Write(header[2:]); e != nil {
		t.Fatal(e)
	}
	if _, e := serverSide.Write(payload); e != nil {
		t.Fatal(e)
	}
	response := readFrame(t, serverSide)
	if response["correlation_id"] != "split" {
		t.Fatalf("fragmented probe was not answered: %#v", response)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("client did not stop")
	}
}
