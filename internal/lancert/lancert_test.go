package lancert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHostname(t *testing.T) {
	if got := Hostname(net.ParseIP("192.168.1.10")); got != "192-168-1-10.local-ip.medicmobile.org" {
		t.Fatalf("Hostname = %q", got)
	}
}

func TestProviderRejectsExpiredAndServesValid(t *testing.T) {
	var notAfter time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cert, key := selfSigned(t, notAfter)
		json.NewEncoder(w).Encode(map[string]string{"fullchain": cert, "privkey": key, "cert": cert, "chain": ""})
	}))
	defer srv.Close()

	notAfter = time.Now().Add(-time.Hour)
	if _, err := NewProvider(context.Background(), srv.URL, slog.Default()); err == nil {
		t.Fatal("expired certificate accepted")
	}
	notAfter = time.Now().Add(90 * 24 * time.Hour)
	p, err := NewProvider(context.Background(), srv.URL, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	c, _ := p.GetCertificate(nil)
	if c == nil || c.Leaf.Subject.CommonName != "*."+Zone {
		t.Fatalf("unexpected certificate %+v", c)
	}
}

func selfSigned(t *testing.T, notAfter time.Time) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "*." + Zone},
		NotBefore:    notAfter.Add(-100 * 24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}))
}
