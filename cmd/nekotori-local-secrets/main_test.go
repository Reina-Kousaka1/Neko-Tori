package main

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCreateBundleProducesDistinctVerifiedIdentities(t *testing.T) {
	parent := t.TempDir()
	output := filepath.Join(parent, "test-secrets")
	if err := createBundle(output, time.Now().UTC()); err != nil {
		t.Fatal("create local bundle")
	}

	entries, err := os.ReadDir(output)
	if err != nil {
		t.Fatal("read bundle directory")
	}
	if len(entries) != len(bundleFiles) {
		t.Fatalf("bundle has %d files, want %d", len(entries), len(bundleFiles))
	}
	for _, name := range bundleFiles {
		info, err := os.Stat(filepath.Join(output, name))
		if err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s permissions are too broad: %o", name, info.Mode().Perm())
		}
	}

	masterKey, err := os.ReadFile(filepath.Join(output, "nekodb-master.key"))
	if err != nil || len(masterKey) != 32 {
		t.Fatalf("master key length = %d, err = %v; want 32 bytes", len(masterKey), err)
	}
	spoolKey, err := os.ReadFile(filepath.Join(output, "nekotori-automod-spool.key"))
	if err != nil || len(spoolKey) != 64 {
		t.Fatalf("AutoMod spool key length=%d err=%v", len(spoolKey), err)
	}
	if _, err := hex.DecodeString(string(spoolKey)); err != nil {
		t.Fatal("AutoMod spool key is not valid hexadecimal")
	}

	serverCA := loadCert(t, filepath.Join(output, "nekodb-server-ca.pem"))
	clientCA := loadCert(t, filepath.Join(output, "nekodb-client-ca.pem"))
	verifyLeaf(t, output, "nekodb-server-cert.pem", "nekodb-server-key.pem", serverCA, x509.ExtKeyUsageServerAuth, serverName)
	verifyLeaf(t, output, "nekodb-health-cert.pem", "nekodb-health-key.pem", clientCA, x509.ExtKeyUsageClientAuth, healthIdentity)
	verifyLeaf(t, output, "nekotori-client-cert.pem", "nekotori-client-key.pem", clientCA, x509.ExtKeyUsageClientAuth, nekotoriIdentity)

	if fileDigest(t, filepath.Join(output, "nekodb-health-key.pem")) == fileDigest(t, filepath.Join(output, "nekotori-client-key.pem")) {
		t.Fatal("health and application client keys must be distinct")
	}
}

func TestCreateBundleRefusesExistingDirectoryWithoutChangingIt(t *testing.T) {
	parent := t.TempDir()
	output := filepath.Join(parent, "occupied")
	if err := os.Mkdir(output, 0o700); err != nil {
		t.Fatal("create occupied destination")
	}
	marker := filepath.Join(output, "keep.txt")
	if err := os.WriteFile(marker, []byte("preserve"), 0o600); err != nil {
		t.Fatal("create destination marker")
	}
	if err := createBundle(output, time.Now().UTC()); err == nil {
		t.Fatal("expected existing directory to be refused")
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "preserve" {
		t.Fatalf("existing destination changed: data=%q err=%v", data, err)
	}
}

func TestRunDoesNotPrintCredentialMaterial(t *testing.T) {
	parent := t.TempDir()
	output := filepath.Join(parent, "bundle")
	var textOutput strings.Builder
	if err := run([]string{"--output", output}, &textOutput); err != nil {
		t.Fatal("run generator")
	}
	key, err := os.ReadFile(filepath.Join(output, "nekodb-master.key"))
	if err != nil {
		t.Fatal("read generated test key")
	}
	if strings.Contains(textOutput.String(), string(key)) || strings.Contains(textOutput.String(), "token") && strings.Contains(textOutput.String(), "=") {
		t.Fatal("generator output appears to disclose credential material")
	}
	spoolKey, err := os.ReadFile(filepath.Join(output, "nekotori-automod-spool.key"))
	if err != nil || strings.Contains(textOutput.String(), string(spoolKey)) {
		t.Fatal("generator output appears to disclose the AutoMod spool key")
	}
}

func loadCert(t *testing.T, path string) *x509.Certificate {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read certificate %s", filepath.Base(path))
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatalf("invalid certificate PEM: %s", filepath.Base(path))
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse certificate %s", filepath.Base(path))
	}
	return cert
}

func verifyLeaf(t *testing.T, directory, certName, keyName string, root *x509.Certificate, usage x509.ExtKeyUsage, identity string) {
	t.Helper()
	cert := loadCert(t, filepath.Join(directory, certName))
	keyData, err := os.ReadFile(filepath.Join(directory, keyName))
	if err != nil {
		t.Fatalf("read key %s", filepath.Base(keyName))
	}
	block, _ := pem.Decode(keyData)
	if block == nil {
		t.Fatalf("invalid key PEM: %s", filepath.Base(keyName))
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("parse key %s", filepath.Base(keyName))
	}
	privateKey, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || !privateKey.PublicKey.Equal(cert.PublicKey) {
		t.Fatalf("private key does not match %s", filepath.Base(certName))
	}

	roots := x509.NewCertPool()
	roots.AddCert(root)
	options := x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{usage}, CurrentTime: time.Now()}
	if usage == x509.ExtKeyUsageServerAuth {
		options.DNSName = identity
	} else {
		parsedURI, err := parseIdentityURI(identity)
		if err != nil {
			t.Fatal("invalid test URI")
		}
		options.DNSName = ""
		options.Intermediates = x509.NewCertPool()
		if len(cert.URIs) != 1 || cert.URIs[0].String() != parsedURI.String() {
			t.Fatalf("unexpected client identity URI in %s", filepath.Base(certName))
		}
	}
	if _, err := cert.Verify(options); err != nil {
		t.Fatalf("verify %s: %v", filepath.Base(certName), err)
	}
}

func fileDigest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read key for comparison")
	}
	return string(data)
}
