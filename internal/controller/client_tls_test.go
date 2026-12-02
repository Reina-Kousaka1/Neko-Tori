package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "NC integration test CA"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	der, e := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	cert, e := x509.ParseCertificate(der)
	if e != nil {
		t.Fatal(e)
	}
	return cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
func testLeaf(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, dns string, usage x509.ExtKeyUsage, serial int64) ([]byte, []byte) {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "ignored-cn"}, DNSNames: []string{dns}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
	der, e := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if e != nil {
		t.Fatal(e)
	}
	priv, e := x509.MarshalPKCS8PrivateKey(key)
	if e != nil {
		t.Fatal(e)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv})
}
func writePair(t *testing.T, dir, name string, cert, key []byte) (string, string) {
	t.Helper()
	certPath := filepath.Join(dir, name+".pem")
	keyPath := filepath.Join(dir, name+"-key.pem")
	if e := os.WriteFile(certPath, cert, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(keyPath, key, 0600); e != nil {
		t.Fatal(e)
	}
	return certPath, keyPath
}

func TestMutualTLSProtocolV1AgainstMockController(t *testing.T) {
	dir := t.TempDir()
	ca, caKey, caPEM := testCA(t)
	caPath := filepath.Join(dir, "ca.pem")
	if e := os.WriteFile(caPath, caPEM, 0600); e != nil {
		t.Fatal(e)
	}
	clientCert, clientKey := testLeaf(t, ca, caKey, "neko-tori", x509.ExtKeyUsageClientAuth, 2)
	clientCertPath, clientKeyPath := writePair(t, dir, "client", clientCert, clientKey)
	serverCert, serverKey := testLeaf(t, ca, caKey, "nc.test", x509.ExtKeyUsageServerAuth, 3)
	pair, e := tls.X509KeyPair(serverCert, serverKey)
	if e != nil {
		t.Fatal(e)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	listener, e := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots})
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	c, e := New(Config{Address: listener.Addr().String(), ServerName: "nc.test", CAFile: caPath, CertificateFile: clientCertPath, PrivateKeyFile: clientKeyPath, Version: "test", HeartbeatInterval: time.Second, Health: func() Health { return Healthy }})
	if e != nil {
		t.Fatal(e)
	}
	serverDone := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverDone <- err
			return
		}
		defer conn.Close()
		hb := readFrame(t, conn)
		if hb["type"] != "heartbeat" || hb["service_id"] != "neko-tori" || hb["health"] != "HEALTHY" {
			serverDone <- errors.New("unexpected heartbeat")
			return
		}
		writeFrame(t, conn, map[string]any{"protocol_version": 1, "type": "health_request", "service_id": "neko-tori", "correlation_id": "probe-mtls"})
		response := readFrame(t, conn)
		if response["type"] != "health_response" || response["correlation_id"] != "probe-mtls" {
			serverDone <- errors.New("unexpected health response")
			return
		}
		serverDone <- nil
	}()
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- c.Run(ctx) }()
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("mock controller did not complete mTLS exchange")
	}
	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("client failed to stop cleanly")
	}
}

func TestNewRejectsWrongClientCertificateIdentity(t *testing.T) {
	dir := t.TempDir()
	ca, caKey, caPEM := testCA(t)
	caPath := filepath.Join(dir, "ca.pem")
	if e := os.WriteFile(caPath, caPEM, 0600); e != nil {
		t.Fatal(e)
	}
	cert, key := testLeaf(t, ca, caKey, "midnight-neko", x509.ExtKeyUsageClientAuth, 4)
	certPath, keyPath := writePair(t, dir, "wrong", cert, key)
	if _, e := New(Config{Address: "127.0.0.1:1", ServerName: "nc.test", CAFile: caPath, CertificateFile: certPath, PrivateKeyFile: keyPath, Version: "test", HeartbeatInterval: time.Second, Health: func() Health { return Healthy }}); e == nil {
		t.Fatal("wrong managed service certificate was accepted")
	}
}

var _ net.Conn
