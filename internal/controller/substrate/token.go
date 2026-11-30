package substrate

import (
	"context"
	"fmt"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// defaultTokenExpiration is the lifetime the controller asks for, the shortest
// the API server issues.
const defaultTokenExpiration = 10 * time.Minute

// ServiceAccountTokenSource mints tokens for one ServiceAccount by the
// TokenRequest API and keeps each until most of its lifetime has passed.
//
// The controller calls Substrate's API as that ServiceAccount, ate-client in
// ate-system, which Substrate makes a bootstrap global owner, rather than as
// its own: so the controller's own account gains no standing rights in
// Substrate, and the right to act as a global owner is the right to create
// serviceaccounts/token for that one ServiceAccount, which the deployment
// grants with a Role in that namespace. Nothing is stored: a token lives in
// memory for at most its ten minutes.
type ServiceAccountTokenSource struct {
	// Client creates the TokenRequest, on the serviceaccounts/token
	// subresource.
	Client client.Client
	// Namespace and Name are the ServiceAccount's.
	Namespace string
	Name      string
	// Audience is the API server's audience, such as api.ate-system.svc.
	Audience string
	// Expiration is the lifetime asked for. Zero is ten minutes.
	Expiration time.Duration

	now func() time.Time

	mu        sync.Mutex
	token     string
	refreshAt time.Time
}

// Token returns a cached token, or a new one once four fifths of the cached
// one's lifetime have passed.
func (s *ServiceAccountTokenSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	if s.token != "" && now().Before(s.refreshAt) {
		return s.token, nil
	}
	expiration := s.Expiration
	if expiration == 0 {
		expiration = defaultTokenExpiration
	}
	seconds := int64(expiration / time.Second)
	tr := &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{
			Audiences:         []string{s.Audience},
			ExpirationSeconds: &seconds,
		},
	}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: s.Namespace, Name: s.Name}}
	issued := now()
	if err := s.Client.SubResource("token").Create(ctx, sa, tr); err != nil {
		return "", &credentialError{err: fmt.Errorf("requesting a token for ServiceAccount %s/%s: %w", s.Namespace, s.Name, err)}
	}
	if tr.Status.Token == "" {
		return "", &credentialError{err: fmt.Errorf("the token request for ServiceAccount %s/%s returned no token", s.Namespace, s.Name)}
	}
	lifetime := tr.Status.ExpirationTimestamp.Sub(issued)
	if lifetime <= 0 {
		lifetime = expiration
	}
	s.token = tr.Status.Token
	s.refreshAt = issued.Add(lifetime * 4 / 5)
	return s.token, nil
}

// credentialError marks a failure to obtain the token, which the reconciler
// reports as CredentialsNotFound rather than as a Substrate error.
type credentialError struct{ err error }

func (e *credentialError) Error() string { return e.err.Error() }
func (e *credentialError) Unwrap() error { return e.err }
