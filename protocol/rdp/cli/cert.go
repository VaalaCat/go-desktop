package cli

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/VaalaCat/go-desktop/internal/cliconfig"
)

// generateCertificate creates exclusively new TLS identity files, never
// overwrites existing certificates/keys, and writes the key with 0600 mode.
// The operator must distribute the fingerprint or certificate from a trusted
// channel; this self-signed identity is not a public CA certificate.
func generateCertificate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("go-desktop rdp-cert", flag.ContinueOnError)
	fs.SetOutput(stderr)
	certFile := fs.String("tls-cert", "rdp-cert.pem", "new certificate PEM")
	keyFile := fs.String("tls-key", "rdp-key.pem", "new private key PEM")
	host := fs.String("host", "127.0.0.1", "certificate IP literal or DNS hostname")
	if err := cliconfig.Parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || *certFile == "" || *keyFile == "" || filepath.Clean(*certFile) == filepath.Clean(*keyFile) ||
		len(*host) == 0 || len(*host) > 253 || strings.ContainsAny(*host, "*\x00\r\n ") {
		return errors.New("certificate requires distinct output paths and one concrete host")
	}
	ip := net.ParseIP(*host)
	if ip != nil && (ip.IsUnspecified() || ip.IsMulticast()) {
		return errors.New("certificate host must be concrete")
	}
	if ip == nil && strings.ContainsAny(*host, ":/[]") {
		return errors.New("invalid DNS host")
	}
	pair, err := makeCertificate(*host)
	if err != nil {
		return err
	}
	der := pair.Certificate[0]
	key := pair.PrivateKey
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	defer clear(keyDER)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	defer clear(keyPEM)
	if err := writeNew(*keyFile, keyPEM, 0600); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(*keyFile)
		}
	}()
	if err := writeNew(*certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		return err
	}
	ok = true
	fingerprint := sha256.Sum256(der)
	_, err = fmt.Fprintf(stdout, "Created TLS certificate (self-signed, 30 days) and private key.\nCertificate SHA256: %s\n", hex.EncodeToString(fingerprint[:]))
	return err
}

// LoadCertificate 读取 PEM 证书，或生成有效期 30 天的内存证书。
func LoadCertificate(host, certFile, keyFile string) (tls.Certificate, error) {
	// 1. 读取显式 TLS 身份，未指定时创建临时身份。
	if (certFile == "") != (keyFile == "") {
		return tls.Certificate{}, errors.New("--tls-cert and --tls-key must be supplied together")
	}
	if certFile == "" {
		return makeCertificate(host)
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("cannot load TLS certificate and key: %w", err)
	}
	return cert, nil
}

// CertificateFingerprint 计算 TLS 叶证书的 SHA-256 指纹。
func CertificateFingerprint(cert tls.Certificate) string {
	// 1. 将证书指纹格式化为 SHA256:hex。
	digest := sha256.Sum256(cert.Certificate[0])
	return "SHA256:" + hex.EncodeToString(digest[:])
}

// makeCertificate creates an in-memory TLS identity with a host SAN.
func makeCertificate(host string) (tls.Certificate, error) {
	ip := net.ParseIP(host)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	if serial.Sign() == 0 {
		serial = big.NewInt(1)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    now.Add(-5 * time.Minute), NotAfter: now.Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip != nil {
		cert.IPAddresses = []net.IP{ip}
	} else {
		cert.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
func writeNew(path string, b []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, err := f.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
