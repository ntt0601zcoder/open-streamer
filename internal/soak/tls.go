package soak

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"net"
	"time"
)

// initTLSLife is how long the soak's certificates are valid from init: a
// soak that starts over several times fits in it.
const initTLSLife = 60 * 24 * time.Hour

// initTLS makes a CA and a certificate that it signs for 127.0.0.1,
// localhost and apiHost, an IP address, all as PEM. The CA's key is kept
// nowhere, so nothing else can be signed with it.
func initTLS(apiHost string, now time.Time) (cert, key, ca []byte, err error) {
	from, to := now.Add(-time.Hour), now.Add(initTLSLife) // an hour for a clock that is set back
	authority, authorityKey, err := initSign(&x509.Certificate{
		Subject:   pkix.Name{CommonName: "Open Streamer soak CA"},
		NotBefore: from, NotAfter: to,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
	}, nil, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1)}
	if ip := net.ParseIP(apiHost); !ip.Equal(ips[0]) {
		ips = append(ips, ip)
	}
	leaf, leafKey, err := initSign(&x509.Certificate{
		Subject:   pkix.Name{CommonName: "Open Streamer soak"},
		NotBefore: from, NotAfter: to,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{"localhost"},
		IPAddresses: ips,
	}, authority, authorityKey)
	if err != nil {
		return nil, nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("soak: encode the certificate's key: %w", err)
	}
	block := func(kind string, der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}) }
	return block("CERTIFICATE", leaf.Raw), block("PRIVATE KEY", keyDER), block("CERTIFICATE", authority.Raw), nil
}

// initSign makes a certificate and its new key, signed by parent's key, or
// by its own when parent is nil. Its serial number is a random one.
func initSign(c, parent *x509.Certificate, by *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("soak: make a key: %w", err)
	}
	if parent == nil {
		parent, by = c, key
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent, &key.PublicKey, by)
	if err != nil {
		return nil, nil, fmt.Errorf("soak: sign a certificate: %w", err)
	}
	made, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, fmt.Errorf("soak: read a certificate back: %w", err)
	}
	return made, key, nil
}
