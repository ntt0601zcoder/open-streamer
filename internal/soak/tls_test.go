package soak

import (
	"crypto/x509"
	"math/big"
	"testing"
	"time"
)

// TestInitTLSRefuses: a certificate that cannot be made is an error, and
// comes with no key and no half of the files.
func TestInitTLSRefuses(t *testing.T) {
	cert, key, ca, err := initTLS("not-an-address", time.Now())
	if err == nil || cert != nil || key != nil || ca != nil {
		t.Errorf("initTLS for a host that is no IP address: error %v, %d, %d and %d bytes; want an error and no bytes",
			err, len(cert), len(key), len(ca))
	}
	made, signer, err := initSign(&x509.Certificate{SerialNumber: big.NewInt(-1)}, nil, nil)
	if err == nil || made != nil || signer != nil {
		t.Errorf("initSign with a serial number below 0: error %v, a certificate %t, a key %t; want an error alone",
			err, made != nil, signer != nil)
	}
}
