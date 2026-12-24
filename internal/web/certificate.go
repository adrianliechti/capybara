package web

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"strings"
	"time"
)

// Certificate returns old if it is good for the key, or else a new one.
// Browsers show the hash of the whole certificate and remember it, so it has
// to stay the same.
func Certificate(key *ecdsa.PrivateKey, old []byte, now time.Time) ([]byte, error) {
	if c, err := x509.ParseCertificate(old); err == nil && key.PublicKey.Equal(c.PublicKey) &&
		now.After(c.NotBefore) && now.Before(c.NotAfter) {
		return old, nil
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		Subject:      pkix.Name{CommonName: "Capybara"},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	return x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
}

// Fingerprint is a hash like browsers show it, as 7D:3A and so on.
func Fingerprint(certificate []byte) string {
	sum := sha256.Sum256(certificate)
	var parts []string
	for _, b := range sum {
		parts = append(parts, hex.EncodeToString([]byte{b}))
	}
	return strings.ToUpper(strings.Join(parts, ":"))
}
