package substrate

import (
	"context"
	"fmt"
	"net"
	"sort"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"go.holos.run/controller/internal/substrate"
	ateapi "go.holos.run/controller/internal/substrate/ateapi/v1"
)

// fakeSubstrate is an in-memory Control service, served over a real gRPC
// connection on a bufconn listener, holding the atespaces, access policies,
// actor templates, actors and tags the reconciler reads and writes.
type fakeSubstrate struct {
	ateapi.UnimplementedControlServer

	mu        sync.Mutex
	nextUID   int
	atespaces map[string]string // name -> uid
	policies  map[string]*ateapi.AccessPolicy
	templates map[string][]string
	actors    map[string][]string
	tags      map[string][]string
	calls     []string

	// deleteBlocked is how many DeleteAtespace calls answer
	// FailedPrecondition, as Substrate does while an actor is still deleting.
	deleteBlocked int
	// failPolicyUpdate, if set, is UpdateAtespaceAccessPolicy's error.
	failPolicyUpdate error
	// hang makes GetAtespaceAccessPolicy wait until its caller gives up, as
	// a stuck API server would.
	hang bool
	// callTimeout is the client's per-call bound; zero is the default.
	callTimeout time.Duration
}

func newFakeSubstrate() *fakeSubstrate {
	return &fakeSubstrate{
		atespaces: map[string]string{},
		policies:  map[string]*ateapi.AccessPolicy{},
		templates: map[string][]string{},
		actors:    map[string][]string{},
		tags:      map[string][]string{},
	}
}

func (f *fakeSubstrate) uid() string {
	f.nextUID++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextUID)
}

func (f *fakeSubstrate) record(_ context.Context, call string) {
	f.calls = append(f.calls, call)
}

// callCount is how many times method was called.
func (f *fakeSubstrate) callCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

func (f *fakeSubstrate) policy(name string) *ateapi.AccessPolicy {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.policies[name]
	if !ok {
		return nil
	}
	return proto.Clone(p).(*ateapi.AccessPolicy)
}

func (f *fakeSubstrate) CreateAtespace(ctx context.Context, req *ateapi.CreateAtespaceRequest) (*ateapi.Atespace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "CreateAtespace")
	name := req.GetAtespace().GetMetadata().GetName()
	if _, ok := f.atespaces[name]; ok {
		return nil, status.Error(codes.AlreadyExists, "atespace exists")
	}
	uid := f.uid()
	f.atespaces[name] = uid
	return &ateapi.Atespace{Metadata: &ateapi.ResourceMetadata{Name: name, Uid: uid, Version: 1}}, nil
}

func (f *fakeSubstrate) GetAtespace(ctx context.Context, req *ateapi.GetAtespaceRequest) (*ateapi.Atespace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "GetAtespace")
	name := req.GetAtespace().GetName()
	uid, ok := f.atespaces[name]
	if !ok {
		return nil, status.Error(codes.NotFound, "no atespace")
	}
	return &ateapi.Atespace{Metadata: &ateapi.ResourceMetadata{Name: name, Uid: uid, Version: 1}}, nil
}

func (f *fakeSubstrate) DeleteAtespace(ctx context.Context, req *ateapi.DeleteAtespaceRequest) (*ateapi.Atespace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "DeleteAtespace")
	name := req.GetAtespace().GetName()
	uid, ok := f.atespaces[name]
	if !ok {
		return nil, status.Error(codes.NotFound, "no atespace")
	}
	if want := req.GetOptions().GetUid(); want != "" && want != uid {
		return nil, status.Error(codes.FailedPrecondition, "uid mismatch")
	}
	if f.deleteBlocked > 0 {
		f.deleteBlocked--
		return nil, status.Error(codes.FailedPrecondition, "actors remain")
	}
	if len(f.actors[name]) > 0 || len(f.tags[name]) > 0 {
		return nil, status.Error(codes.FailedPrecondition, "actors or tags remain")
	}
	delete(f.atespaces, name)
	delete(f.policies, name)
	return &ateapi.Atespace{Metadata: &ateapi.ResourceMetadata{Name: name, Uid: uid}}, nil
}

func (f *fakeSubstrate) GetAtespaceAccessPolicy(ctx context.Context, req *ateapi.GetAtespaceAccessPolicyRequest) (*ateapi.AccessPolicy, error) {
	f.mu.Lock()
	hang := f.hang
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "GetAtespaceAccessPolicy")
	p, ok := f.policies[req.GetAtespace().GetName()]
	if !ok {
		return nil, status.Error(codes.NotFound, "no policy")
	}
	return proto.Clone(p).(*ateapi.AccessPolicy), nil
}

func (f *fakeSubstrate) CreateAtespaceAccessPolicy(ctx context.Context, req *ateapi.CreateAtespaceAccessPolicyRequest) (*ateapi.AccessPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "CreateAtespaceAccessPolicy")
	name := req.GetAtespace().GetName()
	if _, ok := f.atespaces[name]; !ok {
		return nil, status.Error(codes.NotFound, "no atespace")
	}
	if _, ok := f.policies[name]; ok {
		return nil, status.Error(codes.AlreadyExists, "policy exists")
	}
	p := proto.Clone(req.GetAccessPolicy()).(*ateapi.AccessPolicy)
	p.Metadata.Uid = f.uid()
	p.Metadata.Version = 1
	f.policies[name] = p
	return proto.Clone(p).(*ateapi.AccessPolicy), nil
}

func (f *fakeSubstrate) UpdateAtespaceAccessPolicy(ctx context.Context, req *ateapi.UpdateAtespaceAccessPolicyRequest) (*ateapi.AccessPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "UpdateAtespaceAccessPolicy")
	if f.failPolicyUpdate != nil {
		return nil, f.failPolicyUpdate
	}
	name := req.GetAtespace().GetName()
	cur, ok := f.policies[name]
	if !ok {
		return nil, status.Error(codes.NotFound, "no policy")
	}
	md := req.GetAccessPolicy().GetMetadata()
	if md.GetUid() != cur.GetMetadata().GetUid() || md.GetVersion() != cur.GetMetadata().GetVersion() {
		return nil, status.Error(codes.FailedPrecondition, "uid or version mismatch")
	}
	p := proto.Clone(req.GetAccessPolicy()).(*ateapi.AccessPolicy)
	p.Metadata.Version = cur.GetMetadata().GetVersion() + 1
	f.policies[name] = p
	return proto.Clone(p).(*ateapi.AccessPolicy), nil
}

func (f *fakeSubstrate) ListActorTemplates(ctx context.Context, req *ateapi.ListActorTemplatesRequest) (*ateapi.ListActorTemplatesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "ListActorTemplates")
	resp := &ateapi.ListActorTemplatesResponse{}
	for _, n := range f.templates[req.GetAtespace()] {
		resp.ActorTemplates = append(resp.ActorTemplates, &ateapi.ActorTemplate{Metadata: &ateapi.ResourceMetadata{Atespace: req.GetAtespace(), Name: n}})
	}
	return resp, nil
}

func (f *fakeSubstrate) DeleteActorTemplate(ctx context.Context, req *ateapi.DeleteActorTemplateRequest) (*ateapi.ActorTemplate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "DeleteActorTemplate")
	ref := req.GetActorTemplate()
	f.templates[ref.GetAtespace()] = without(f.templates[ref.GetAtespace()], ref.GetName())
	return &ateapi.ActorTemplate{}, nil
}

func (f *fakeSubstrate) ListActors(ctx context.Context, req *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "ListActors")
	// One actor a page, after the page token's name, as a keyset page, so
	// the paging loop is exercised.
	resp := &ateapi.ListActorsResponse{}
	after := req.GetOptions().GetPageToken()
	for _, n := range f.actors[req.GetAtespace()] {
		if n > after {
			resp.Actors = []*ateapi.Actor{{Metadata: &ateapi.ResourceMetadata{Atespace: req.GetAtespace(), Name: n}}}
			resp.NextPageToken = n
			break
		}
	}
	return resp, nil
}

func (f *fakeSubstrate) DeleteActor(ctx context.Context, req *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "DeleteActor")
	ref := req.GetActor()
	f.actors[ref.GetAtespace()] = without(f.actors[ref.GetAtespace()], ref.GetName())
	return &ateapi.Actor{}, nil
}

func (f *fakeSubstrate) ListTags(ctx context.Context, req *ateapi.ListTagsRequest) (*ateapi.ListTagsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "ListTags")
	resp := &ateapi.ListTagsResponse{}
	for _, n := range f.tags[req.GetAtespace()] {
		resp.Tags = append(resp.Tags, &ateapi.Tag{Metadata: &ateapi.ResourceMetadata{Atespace: req.GetAtespace(), Name: n}})
	}
	return resp, nil
}

func (f *fakeSubstrate) DeleteTag(ctx context.Context, req *ateapi.DeleteTagRequest) (*ateapi.Tag, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "DeleteTag")
	ref := req.GetTag()
	f.tags[ref.GetAtespace()] = without(f.tags[ref.GetAtespace()], ref.GetName())
	return &ateapi.Tag{}, nil
}

func without(names []string, name string) []string {
	out := names[:0:0]
	for _, n := range names {
		if n != name {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// fakeConn is a Control over the bufconn connection.
type fakeConn struct {
	ateapi.ControlClient
	conn *grpc.ClientConn
}

func (c *fakeConn) Close() error { return c.conn.Close() }

// serve starts f on a bufconn listener and returns a Connect that dials it.
func (f *fakeSubstrate) serve(t *testing.T) func(context.Context) (Control, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	ateapi.RegisterControlServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return func(context.Context) (Control, error) {
		conn, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithUnaryInterceptor(substrate.CallTimeout(f.callTimeout)),
		)
		if err != nil {
			return nil, err
		}
		return &fakeConn{ControlClient: ateapi.NewControlClient(conn), conn: conn}, nil
	}
}

// fakeTokens is a TokenSource that returns a placeholder token, or err.
type fakeTokens struct{ err error }

func (f *fakeTokens) Token(context.Context) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return "placeholder-token", nil
}
