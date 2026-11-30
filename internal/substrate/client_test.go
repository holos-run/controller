package substrate

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
)

type staticTokens string

func (s staticTokens) Token(context.Context) (string, error) { return string(s), nil }

func writeCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "example.test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDial(t *testing.T) {
	ca := writeCA(t)
	junk := filepath.Join(t.TempDir(), "junk.pem")
	if err := os.WriteFile(junk, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		cfg  Config
		ok   bool
	}{
		{"no address", Config{CAFile: ca}, false},
		{"no CA file", Config{Address: "api.example.test:443", CAFile: filepath.Join(t.TempDir(), "absent.pem")}, false},
		{"a CA file with no certificate", Config{Address: "api.example.test:443", CAFile: junk}, false},
		{"valid", Config{Address: "api.example.test:443", CAFile: ca}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := Dial(tc.cfg, staticTokens("placeholder"))
			if (err == nil) != tc.ok {
				t.Fatalf("Dial = %v, want ok %v", err, tc.ok)
			}
			if conn != nil {
				_ = conn.Close()
			}
		})
	}
}

func TestBearer(t *testing.T) {
	b := bearer{tokens: staticTokens("placeholder")}
	md, err := b.GetRequestMetadata(context.Background())
	if err != nil || md["authorization"] != "Bearer placeholder" {
		t.Errorf("metadata = %v, %v", md, err)
	}
	if !b.RequireTransportSecurity() {
		t.Error("a bearer token must need transport security")
	}
}

func TestCallTimeout(t *testing.T) {
	invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		<-ctx.Done()
		return ctx.Err()
	}
	start := time.Now()
	err := CallTimeout(50*time.Millisecond)(context.Background(), "/m", nil, nil, nil, invoker)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("call = %v, want DeadlineExceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("the call was not bounded")
	}

	// A caller's sooner deadline is kept.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	var got time.Time
	_ = CallTimeout(time.Hour)(ctx, "/m", nil, nil, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		got, _ = ctx.Deadline()
		return nil
	})
	if time.Until(got) > time.Minute {
		t.Errorf("deadline = %v, want the caller's", got)
	}
}
