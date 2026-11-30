// Package substrate dials Agent Substrate's gRPC Control service, the API
// kubectl ate calls, for the substrate.holos.run reconcilers.
//
// The generated client is in ateapi/v1, copied unmodified from the holos-run
// fork of Substrate (see the ateapi package), so the controller module does
// not depend on Substrate's module and its Go version.
package substrate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	ateapi "go.holos.run/controller/internal/substrate/ateapi/v1"
)

// TokenSource returns a bearer token Substrate's API accepts: a Kubernetes
// ServiceAccount token whose audience is the API server's.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// Config says where Substrate's API is and how to trust it.
type Config struct {
	// Address is the API's host:port, such as api.ate-system.svc:443. The host
	// is also the name the server's certificate is checked against.
	Address string
	// CAFile is a PEM bundle of the CAs that sign the server's certificate. It
	// is read on every Dial, so a rotated bundle is picked up without a
	// restart.
	CAFile string
	// CallTimeout bounds each call. Zero is DefaultCallTimeout.
	CallTimeout time.Duration
}

// DefaultCallTimeout bounds each call to Substrate's API, as the atespace Job's
// grpcurl -max-time 30 does, so an API that hangs fails the reconcile of one
// Atespace rather than holding a worker, and every Atespace behind it, forever.
const DefaultCallTimeout = 30 * time.Second

// CallTimeout is a unary interceptor that gives each call a deadline of d,
// or keeps the caller's if it is sooner.
func CallTimeout(d time.Duration) grpc.UnaryClientInterceptor {
	if d <= 0 {
		d = DefaultCallTimeout
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

// Conn is an open connection to Substrate's API.
type Conn struct {
	ateapi.ControlClient
	conn *grpc.ClientConn
}

// Close closes the connection.
func (c *Conn) Close() error { return c.conn.Close() }

// Dial opens a connection to Substrate's API that sends a token from tokens on
// every call. It does not block: a server that cannot be reached fails the
// first call.
func Dial(cfg Config, tokens TokenSource) (*Conn, error) {
	if cfg.Address == "" {
		return nil, errors.New("substrate: no API address configured")
	}
	pem, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("substrate: reading CA bundle: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("substrate: CA bundle %s holds no certificate", cfg.CAFile)
	}
	creds := credentials.NewTLS(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	conn, err := grpc.NewClient(cfg.Address,
		grpc.WithTransportCredentials(creds),
		grpc.WithPerRPCCredentials(bearer{tokens: tokens}),
		grpc.WithUnaryInterceptor(CallTimeout(cfg.CallTimeout)),
	)
	if err != nil {
		return nil, fmt.Errorf("substrate: dialing %s: %w", cfg.Address, err)
	}
	return &Conn{ControlClient: ateapi.NewControlClient(conn), conn: conn}, nil
}

// bearer puts a token in each call's authorization header.
type bearer struct {
	tokens TokenSource
}

func (b bearer) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	tok, err := b.tokens.Token(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]string{"authorization": "Bearer " + tok}, nil
}

// RequireTransportSecurity is true: a token is never sent in the clear.
func (bearer) RequireTransportSecurity() bool { return true }

// IsNotFound reports whether err is a gRPC NotFound.
func IsNotFound(err error) bool { return status.Code(err) == codes.NotFound }

// IsAlreadyExists reports whether err is a gRPC AlreadyExists.
func IsAlreadyExists(err error) bool { return status.Code(err) == codes.AlreadyExists }

// IsFailedPrecondition reports whether err is a gRPC FailedPrecondition, which
// DeleteAtespace returns while the atespace still holds actors or tags.
func IsFailedPrecondition(err error) bool { return status.Code(err) == codes.FailedPrecondition }
