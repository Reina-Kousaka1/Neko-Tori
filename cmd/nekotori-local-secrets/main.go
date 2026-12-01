// Command nekotori-local-secrets creates test-only credentials for the isolated
// local NekoDB Compose stack. It never creates a Discord token.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

const (
	serverName         = "nekodb.local"
	healthIdentity     = "spiffe://nekodb.local/apps/nekodb-health-local"
	nekotoriIdentity   = "spiffe://nekodb.local/apps/nekotori-local"
	localCredentialTTL = 365 * 24 * time.Hour
)

var bundleFiles = []string{
	"nekodb-master.key", "nekodb-server-ca.pem", "nekodb-client-ca.pem",
	"nekodb-server-cert.pem", "nekodb-server-key.pem",
	"nekodb-health-cert.pem", "nekodb-health-key.pem",
	"nekotori-client-cert.pem", "nekotori-client-key.pem", "nekotori-automod-spool.key",
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("nekotori-local-secrets", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	output := flags.String("output", "", "new local-only output directory (must not exist)")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *output == "" || out == nil {
		return errors.New("usage: nekotori-local-secrets --output <new-local-secret-directory>")
	}
	absolute, err := filepath.Abs(*output)
	if err != nil {
		return errors.New("invalid output directory")
	}
	if err := createBundle(absolute, time.Now().UTC()); err != nil {
		return errors.New("could not create local test credentials; existing paths were not replaced")
	}
	_, err = fmt.Fprintf(out, "Created test-only NekoDB credentials in %s. No Discord token was created.\n", absolute)
	return err
}

func createBundle(directory string, now time.Time) (resultErr error) {
	parent := filepath.Dir(directory)
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() {
		return errors.New("credential parent directory must already exist")
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		return errors.New("credential output directory must be new")
	}
	created := make([]string, 0, len(bundleFiles))
	complete := false
	defer func() {
		if complete {
			return
		}
		for _, name := range created {
			_ = os.Remove(filepath.Join(directory, name))
		}
		_ = os.Remove(directory)
	}()
	if err := secureCredentialDirectory(directory); err != nil {
		return errors.New("unable to restrict local credential directory access")
	}

	masterKey := make([]byte, 32)
	defer clear(masterKey)
	if _, err := rand.Read(masterKey); err != nil {
		return errors.New("operating system random source unavailable")
	}
	if err := writePrivate(directory, "nekodb-master.key", masterKey); err != nil {
		return err
	}
	created = append(created, "nekodb-master.key")
	autoModSpoolKey := make([]byte, 32)
	defer clear(autoModSpoolKey)
	if _, err := rand.Read(autoModSpoolKey); err != nil {
		return errors.New("operating system random source unavailable")
	}
	if err := writePrivate(directory, "nekotori-automod-spool.key", []byte(hex.EncodeToString(autoModSpoolKey))); err != nil {
		return err
	}
	created = append(created, "nekotori-automod-spool.key")

	serverCA, err := newCA(now, "NekoDB local test server CA")
	if err != nil {
		return err
	}
	clientCA, err := newCA(now, "NekoDB local test client CA")
	if err != nil {
		return err
	}
	if err := writePublic(directory, "nekodb-server-ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCA.cert.Raw})); err != nil {
		return err
	}
	created = append(created, "nekodb-server-ca.pem")
	if err := writePublic(directory, "nekodb-client-ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: clientCA.cert.Raw})); err != nil {
		return err
	}
	created = append(created, "nekodb-client-ca.pem")

	serverCert, serverKey, err := issueLeaf(now, serverCA, "NekoDB local test server", x509.ExtKeyUsageServerAuth, serverName)
	if err != nil {
		return err
	}
	if err := writeLeaf(directory, &created, "nekodb-server-cert.pem", "nekodb-server-key.pem", serverCert, serverKey); err != nil {
		return err
	}
	healthCert, healthKey, err := issueLeaf(now, clientCA, "NekoDB local health client", x509.ExtKeyUsageClientAuth, healthIdentity)
	if err != nil {
		return err
	}
	if err := writeLeaf(directory, &created, "nekodb-health-cert.pem", "nekodb-health-key.pem", healthCert, healthKey); err != nil {
		return err
	}
	toriCert, toriKey, err := issueLeaf(now, clientCA, "Neko-Tori local test client", x509.ExtKeyUsageClientAuth, nekotoriIdentity)
	if err != nil {
		return err
	}
	if err := writeLeaf(directory, &created, "nekotori-client-cert.pem", "nekotori-client-key.pem", toriCert, toriKey); err != nil {
		return err
	}
	if len(created) != len(bundleFiles) {
		return errors.New("incomplete local credential bundle")
	}
	complete = true
	return nil
}

type certificateAuthority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newCA(now time.Time, commonName string) (certificateAuthority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return certificateAuthority{}, errors.New("generate local certificate authority key")
	}
	serial, err := randomSerial()
	if err != nil {
		return certificateAuthority{}, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(localCredentialTTL),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return certificateAuthority{}, errors.New("create local certificate authority")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return certificateAuthority{}, errors.New("parse local certificate authority")
	}
	return certificateAuthority{cert: cert, key: key}, nil
}

func issueLeaf(now time.Time, ca certificateAuthority, commonName string, usage x509.ExtKeyUsage, identity string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, errors.New("generate local certificate key")
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(localCredentialTTL),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{usage},
		BasicConstraintsValid: true,
	}
	if usage == x509.ExtKeyUsageServerAuth {
		template.DNSNames = []string{identity}
	} else {
		uri, parseErr := parseIdentityURI(identity)
		if parseErr != nil {
			return nil, nil, errors.New("invalid local certificate identity")
		}
		template.URIs = []*url.URL{uri}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, nil, errors.New("issue local test certificate")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, errors.New("parse local test certificate")
	}
	return cert, key, nil
}

func parseIdentityURI(value string) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "spiffe" || parsed.Host != "nekodb.local" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("invalid local certificate URI")
	}
	return parsed, nil
}

func writeLeaf(directory string, created *[]string, certName, keyName string, cert *x509.Certificate, key *ecdsa.PrivateKey) error {
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := writePublic(directory, certName, certPEM); err != nil {
		return err
	}
	*created = append(*created, certName)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return errors.New("encode local private key")
	}
	if err := writePrivate(directory, keyName, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})); err != nil {
		return err
	}
	*created = append(*created, keyName)
	clear(keyDER)
	return nil
}

func writePublic(directory, name string, data []byte) error {
	return writeNew(directory, name, data, 0o600)
}

func writePrivate(directory, name string, data []byte) error {
	return writeNew(directory, name, data, 0o600)
}

func writeNew(directory, name string, data []byte, mode os.FileMode) error {
	path := filepath.Join(directory, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return errors.New("create local credential file")
	}
	complete := false
	defer func() {
		_ = file.Close()
		if !complete {
			_ = os.Remove(path)
		}
	}()
	if _, err := file.Write(data); err != nil {
		return errors.New("write local credential file")
	}
	if err := file.Sync(); err != nil {
		return errors.New("sync local credential file")
	}
	if err := file.Close(); err != nil {
		return errors.New("close local credential file")
	}
	complete = true
	return nil
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, errors.New("generate local certificate serial")
	}
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}
	return serial, nil
}
