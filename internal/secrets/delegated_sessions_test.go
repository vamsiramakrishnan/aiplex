package secrets_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// These tests run delegated sessions of several replicas over the generated
// Secret Manager client and count the requests, because its quotas differ:
// 600 metadata reads but 90,000 payload reads per minute.

const project = "fixture-project"

type vaultSecret struct {
	replication *pb.Replication
	versions    []*pb.SecretVersion
	data        [][]byte
}

type vaultServer struct {
	pb.UnimplementedSecretManagerServiceServer
	mu      sync.Mutex
	secrets map[string]*vaultSecret
	calls   map[string]int
	fail    map[string]func() error
}

func (s *vaultServer) enter(method string) error {
	s.calls[method]++
	if f := s.fail[method]; f != nil {
		return f()
	}
	return nil
}

// since returns the requests since the last call of since.
func (s *vaultServer) since() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = map[string]int{}
	return calls
}

func (s *vaultServer) failWith(method string, f func() error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[method] = f
}

func (s *vaultServer) CreateSecret(_ context.Context, r *pb.CreateSecretRequest) (*pb.Secret, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.enter("CreateSecret"); err != nil {
		return nil, err
	}
	name := r.Parent + "/secrets/" + r.SecretId
	if s.secrets[name] != nil {
		return nil, status.Error(codes.AlreadyExists, "exists")
	}
	s.secrets[name] = &vaultSecret{replication: r.Secret.Replication}
	return &pb.Secret{Name: name, Replication: r.Secret.Replication}, nil
}

func (s *vaultServer) GetSecret(_ context.Context, r *pb.GetSecretRequest) (*pb.Secret, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.enter("GetSecret"); err != nil {
		return nil, err
	}
	if sec := s.secrets[r.Name]; sec != nil {
		return &pb.Secret{Name: r.Name, Replication: sec.replication}, nil
	}
	return nil, status.Error(codes.NotFound, "absent")
}

func (s *vaultServer) AddSecretVersion(_ context.Context, r *pb.AddSecretVersionRequest) (*pb.SecretVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.enter("AddSecretVersion"); err != nil {
		return nil, err
	}
	sec := s.secrets[r.Parent]
	if sec == nil {
		return nil, status.Error(codes.NotFound, "absent")
	}
	stored := &pb.ReplicationStatus{ReplicationStatus: &pb.ReplicationStatus_Automatic{Automatic: &pb.ReplicationStatus_AutomaticStatus{}}}
	if replicas := sec.replication.GetUserManaged().GetReplicas(); len(replicas) > 0 {
		managed := &pb.ReplicationStatus_UserManagedStatus{}
		for _, one := range replicas {
			managed.Replicas = append(managed.Replicas, &pb.ReplicationStatus_UserManagedStatus_ReplicaStatus{Location: one.Location})
		}
		stored = &pb.ReplicationStatus{ReplicationStatus: &pb.ReplicationStatus_UserManaged{UserManaged: managed}}
	}
	v := &pb.SecretVersion{Name: r.Parent + "/versions/" + strconv.Itoa(len(sec.versions)+1), State: pb.SecretVersion_ENABLED, CreateTime: timestamppb.Now(), ReplicationStatus: stored}
	sec.versions, sec.data = append(sec.versions, v), append(sec.data, append([]byte(nil), r.Payload.Data...))
	return v, nil
}

func (s *vaultServer) find(name string) (*vaultSecret, int, error) {
	parent, number, _ := strings.Cut(name, "/versions/")
	sec := s.secrets[parent]
	if sec == nil || len(sec.versions) == 0 {
		return nil, 0, status.Error(codes.NotFound, "absent")
	}
	if number == "latest" {
		return sec, len(sec.versions) - 1, nil
	}
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || n > len(sec.versions) {
		return nil, 0, status.Error(codes.NotFound, "absent")
	}
	return sec, n - 1, nil
}

func (s *vaultServer) GetSecretVersion(_ context.Context, r *pb.GetSecretVersionRequest) (*pb.SecretVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.enter("GetSecretVersion"); err != nil {
		return nil, err
	}
	sec, i, err := s.find(r.Name)
	if err != nil {
		return nil, err
	}
	return sec.versions[i], nil
}

func (s *vaultServer) AccessSecretVersion(_ context.Context, r *pb.AccessSecretVersionRequest) (*pb.AccessSecretVersionResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.enter("AccessSecretVersion"); err != nil {
		return nil, err
	}
	sec, i, err := s.find(r.Name)
	if err != nil {
		return nil, err
	}
	if sec.versions[i].State != pb.SecretVersion_ENABLED {
		return nil, status.Error(codes.FailedPrecondition, "destroyed")
	}
	return &pb.AccessSecretVersionResponse{Name: sec.versions[i].Name, Payload: &pb.SecretPayload{Data: sec.data[i]}}, nil
}

func (s *vaultServer) DestroySecretVersion(_ context.Context, r *pb.DestroySecretVersionRequest) (*pb.SecretVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.enter("DestroySecretVersion"); err != nil {
		return nil, err
	}
	sec, i, err := s.find(r.Name)
	if err != nil {
		return nil, err
	}
	sec.versions[i].State, sec.data[i] = pb.SecretVersion_DESTROYED, nil
	return sec.versions[i], nil
}

// provider answers refresh requests with access-1, access-2 and so on.
type provider struct {
	calls  atomic.Int32
	refuse atomic.Bool
	rotate atomic.Bool // replaces the refresh token on every use
}

func (p *provider) RoundTrip(*http.Request) (*http.Response, error) {
	n, rotated := p.calls.Add(1), ""
	if p.rotate.Load() {
		rotated = fmt.Sprintf(`"refresh_token":"rotated-%d",`, n)
	}
	code, body := http.StatusOK, fmt.Sprintf(`{"token_type":"Bearer","access_token":"access-%d",%s"expires_in":3600}`, n, rotated)
	if p.refuse.Load() {
		code, body = http.StatusBadRequest, `{"error":"invalid_grant","error_subtype":"invalid_rapt"}`
	}
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type fleet struct {
	t       *testing.T
	vault   *vaultServer
	manager *secrets.Manager
	records resources.Store
	idp     *provider
}

func newFleet(t *testing.T) *fleet {
	t.Helper()
	vault := &vaultServer{secrets: map[string]*vaultSecret{}, calls: map[string]int{}, fail: map[string]func() error{}}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pb.RegisterSecretManagerServiceServer(server, vault)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///vault", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	client, err := secretmanager.NewClient(t.Context(), option.WithGRPCConn(conn), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &fleet{t: t, vault: vault, manager: secrets.NewTestManager(client, project), records: resources.NewMemoryStore(), idp: &provider{}}
}

var testProfile = identityplex.OAuthProfile{
	ID: "google-ws", Issuer: "https://accounts.google.com", AuthorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth",
	TokenEndpoint: "https://oauth2.googleapis.com/token", ClientID: "c1", Scopes: []string{"openid"},
	RedirectURIs: []string{"https://app.example.com/cb"}, PKCERequired: true,
}

type replica struct {
	*identityplex.OAuthBroker
	store identityplex.SessionSecretStore
}

// replica starts one with an empty memory, as after a restart.
func (f *fleet) replica(location string, ttl time.Duration) replica {
	f.t.Helper()
	view, err := f.manager.WithVersionPolicy(location, "")
	if err != nil {
		f.t.Fatal(err)
	}
	store, err := connections.NewDelegatedOAuthSessionStore(view, f.records, false)
	if err != nil {
		f.t.Fatal(err)
	}
	b, err := identityplex.NewOAuthBroker(identityplex.OAuthBrokerConfig{HTTP: &http.Client{Transport: f.idp}, Sessions: store, SessionCacheTTL: ttl})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(b.Close)
	return replica{b, store}
}

func (r replica) token(t *testing.T, user string) (string, string) {
	t.Helper()
	tok, err := r.AccessToken(t.Context(), "acme", user, testProfile)
	var unavailable *identityplex.SessionUnavailableError
	switch {
	case err == nil:
		return tok, ""
	case errors.As(err, &unavailable):
		return "", unavailable.Reason
	}
	return "", identityplex.DelegatedOAuthReason(err)
}

func session(t *testing.T, user string, left, age time.Duration) (key string, sealed []byte) {
	t.Helper()
	now := time.Now().UTC()
	sealed, err := identityplex.MarshalSealedSession(identityplex.OAuthSession{
		TenantID: "acme", PrincipalID: user, ProfileID: testProfile.ID, Issuer: testProfile.Issuer, GrantedScopes: testProfile.Scopes,
		AccessToken: "stored-" + user, RefreshToken: "refresh-" + user, ExpiresAt: now.Add(left), UpdatedAt: now.Add(-age),
	})
	if err != nil {
		t.Fatal(err)
	}
	return identityplex.SessionStoreKey("acme", user, testProfile.ID), sealed
}

// release220 stores a session the way 2.2.0 does: one secret per user, its
// latest version counts and nothing else refers to it.
func (f *fleet) release220(location, user string, left time.Duration) {
	f.t.Helper()
	key, sealed := session(f.t, user, left, time.Hour)
	f.write220(location, key, map[string]any{"version": "v1", "tenant_id": "acme", "key": key, "sealed": sealed})
}

func (f *fleet) write220(location, key string, content map[string]any) {
	f.t.Helper()
	name, _ := json.Marshal([2]string{"acme", key})
	sum := sha256.Sum256(name)
	envelope, _ := json.Marshal(content)
	view, err := f.manager.WithVersionPolicy(location, "")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := view.PutVersion(f.t.Context(), "aiplex-oauth-session-"+hex.EncodeToString(sum[:]), envelope); err != nil {
		f.t.Fatal(err)
	}
}

func TestDelegatedSessionsReadNoMetadataAfterARestart(t *testing.T) {
	const users, replicas = 40, 4
	f := newFleet(t)
	for u := range users {
		f.release220("europe-west1", fmt.Sprint("u", u), time.Hour)
	}
	for start, metadata := range []int{users, 0, 0} {
		f.vault.since()
		for range replicas {
			r := f.replica("europe-west1", 5*time.Minute)
			for u := range users {
				if tok, reason := r.token(t, fmt.Sprint("u", u)); tok != fmt.Sprint("stored-u", u) {
					t.Fatalf("start %d: %q %q", start, tok, reason)
				}
			}
		}
		if calls := f.vault.since(); calls["GetSecretVersion"] != metadata || calls["GetSecret"] != 0 {
			t.Fatalf("start %d of %d replicas: %v, want %d metadata reads", start, replicas, calls, metadata)
		}
	}
}

func TestDelegatedSessionThrottling(t *testing.T) {
	secrets.FastRetries(t)
	f := newFleet(t)
	f.release220("europe-west1", "alice", time.Hour)
	r := f.replica("europe-west1", 5*time.Minute)
	throttled := 0
	f.vault.failWith("GetSecretVersion", func() error {
		if throttled++; throttled <= 2 {
			return status.Error(codes.ResourceExhausted, "Quota exceeded")
		}
		return nil
	})
	if tok, reason := r.token(t, "alice"); tok != "stored-alice" {
		t.Fatalf("a short throttle failed the call: %q", reason)
	}
	f.release220("europe-west1", "bob", time.Hour)
	f.vault.failWith("GetSecretVersion", func() error { return status.Error(codes.ResourceExhausted, "Quota exceeded") })
	if _, reason := r.token(t, "bob"); reason != "session_storage_rate_limited" {
		t.Fatalf("a lasting throttle has reason %q", reason)
	}
	f.vault.failWith("GetSecretVersion", nil)
	if tok, reason := r.token(t, "bob"); tok != "stored-bob" {
		t.Fatalf("throttling ended the session: %q", reason)
	}
}

// The generated client would repeat a payload read until the time of the call
// is over, and then report only that.
func TestDelegatedSessionPayloadThrottling(t *testing.T) {
	secrets.FastRetries(t)
	f := newFleet(t)
	f.release220("europe-west1", "alice", time.Hour)
	if tok, reason := f.replica("europe-west1", 5*time.Minute).token(t, "alice"); tok != "stored-alice" {
		t.Fatal(reason)
	}
	for code, want := range map[codes.Code]string{
		codes.ResourceExhausted: "session_storage_rate_limited",
		codes.Unavailable:       "session_storage_unavailable",
	} {
		t.Run(code.String(), func(t *testing.T) {
			r := f.replica("europe-west1", 5*time.Minute)
			f.vault.failWith("AccessSecretVersion", func() error { return status.Error(code, "private detail") })
			f.vault.since()
			if _, reason := r.token(t, "alice"); reason != want {
				t.Fatalf("reason %q, want %q", reason, want)
			}
			if calls := f.vault.since(); calls["AccessSecretVersion"] != 6 {
				t.Fatalf("requests %v", calls)
			}
			for name, read := range map[string]func() error{
				"GetLatest":        func() error { _, err := f.manager.GetLatest(t.Context(), "aiplex-one"); return err },
				"GetLatestVersion": func() error { _, _, err := f.manager.GetLatestVersion(t.Context(), "aiplex-one"); return err },
				"GetVersion": func() error {
					_, err := f.manager.GetVersion(t.Context(), "projects/"+project+"/secrets/aiplex-one/versions/1")
					return err
				},
			} {
				if err := read(); status.Code(err) != code {
					t.Fatalf("%s: %v", name, err)
				}
			}
			failures := 0
			f.vault.failWith("AccessSecretVersion", func() error {
				if failures++; failures <= 2 {
					return status.Error(code, "private detail")
				}
				return nil
			})
			if tok, reason := r.token(t, "alice"); tok != "stored-alice" {
				t.Fatalf("a short failure ended the call: %q", reason)
			}
		})
	}
}

// The guide states these numbers, because the quota for writes limits how many
// users can sign in again in a minute.
func TestDelegatedSessionWriteCost(t *testing.T) {
	for _, location := range []string{"", "europe-west1"} {
		f := newFleet(t)
		r := f.replica(location, 5*time.Minute)
		cost := func(what string, writes, metadata int) {
			t.Helper()
			calls := f.vault.since()
			gotWrites := calls["CreateSecret"] + calls["AddSecretVersion"] + calls["DestroySecretVersion"]
			gotMetadata := calls["GetSecret"] + calls["GetSecretVersion"]
			if location == "" {
				metadata = 0
			}
			if gotWrites != writes || gotMetadata != metadata {
				t.Fatalf("location %q, %s: %v, want %d writes and %d for metadata", location, what, calls, writes, metadata)
			}
		}
		signIn := func() {
			t.Helper()
			key, sealed := session(t, "alice", -time.Minute, 0)
			if err := r.store.Put(t.Context(), "acme", key, sealed); err != nil {
				t.Fatal(err)
			}
		}
		signIn()
		f.vault.since()
		f.idp.rotate.Store(true)
		if tok, reason := r.token(t, "alice"); tok != "access-1" {
			t.Fatal(reason)
		}
		cost("a stored refresh", 2, 1)
		signIn()
		f.vault.since()
		f.idp.refuse.Store(true)
		if _, reason := r.token(t, "alice"); reason != "invalid_rapt" {
			t.Fatal(reason)
		}
		signIn()
		cost("a refused grant and the new sign-in", 3, 2)
	}
}

// Secret Manager allows 150 times as many payload reads as metadata reads.
func TestDelegatedRefusalsReadNoMetadata(t *testing.T) {
	for _, moved := range []bool{false, true} {
		f := newFleet(t)
		f.release220("", "alice", -time.Minute)
		location := ""
		if moved {
			location = "europe-west1"
		}
		r := f.replica(location, 5*time.Minute)
		key, sealed := session(t, "alice", -time.Minute, 0)
		if err := r.store.Put(t.Context(), "acme", key, sealed); err != nil {
			t.Fatal(err)
		}
		f.idp.refuse.Store(true)
		f.vault.since()
		for i := range 21 {
			if _, reason := r.token(t, "alice"); reason != "invalid_rapt" {
				t.Fatalf("moved %v, call %d: %q", moved, i+1, reason)
			}
			if i == 0 {
				f.vault.since()
			}
		}
		if calls := f.vault.since(); calls["AccessSecretVersion"] != 20 || len(calls) != 1 {
			t.Fatalf("moved %v: 20 refused calls made the requests %v", moved, calls)
		}
	}
}

// Secret Manager gives the same answer for a version that is destroyed and for
// one whose key is disabled. Only its metadata tells which it is.
func TestDelegatedSessionBehindADisabledKey(t *testing.T) {
	secrets.FastRetries(t)
	f := newFleet(t)
	f.release220("", "alice", time.Hour)
	r := f.replica("", 0)
	store := r.store.(*connections.SecretManagerSessionStore)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return now }
	if tok, reason := r.token(t, "alice"); tok != "stored-alice" {
		t.Fatal(reason)
	}
	f.vault.failWith("AccessSecretVersion", func() error { return status.Error(codes.FailedPrecondition, "the key is disabled") })
	// The questions for metadata use up their quota. The reason must still lead
	// to the key and not to the quota.
	usedUp := status.Error(codes.ResourceExhausted, "Quota exceeded")
	for i, step := range []struct {
		metadata error
		requests int // the first one and its repetitions
	}{
		{usedUp, 6},
		{status.Error(codes.PermissionDenied, "private"), 1},
		{nil, 1},
		{usedUp, 6},
	} {
		now = now.Add(30 * time.Second)
		f.vault.failWith("GetSecretVersion", func() error { return step.metadata })
		f.vault.since()
		for range 20 {
			if _, reason := r.token(t, "alice"); reason != "session_storage_unavailable" {
				t.Fatalf("step %d: reason %q", i, reason)
			}
		}
		if calls := f.vault.since(); calls["GetSecretVersion"] != step.requests {
			t.Fatalf("step %d: requests %v, want %d for metadata", i, calls, step.requests)
		}
	}
	f.vault.failWith("AccessSecretVersion", nil)
	if tok, reason := r.token(t, "alice"); tok != "stored-alice" {
		t.Fatalf("after the key was enabled again: %q", reason)
	}
}

func TestDelegatedSignOutStopsEveryReplica(t *testing.T) {
	f := newFleet(t)
	f.release220("", "alice", time.Hour)
	a, b := f.replica("", 5*time.Minute), f.replica("", 5*time.Minute)
	for _, r := range []replica{a, b} {
		if tok, reason := r.token(t, "alice"); tok != "stored-alice" {
			t.Fatal(reason)
		}
	}
	f.vault.since()
	for range 20 {
		if tok, reason := b.token(t, "alice"); tok != "stored-alice" {
			t.Fatal(reason)
		}
	}
	if calls := f.vault.since(); len(calls) != 0 {
		t.Fatalf("calls served from memory reached Secret Manager: %v", calls)
	}
	if err := a.Revoke(t.Context(), "acme", "alice", testProfile); err != nil {
		t.Fatal(err)
	}
	if tok, reason := a.token(t, "alice"); tok != "" || reason != "signed_out" {
		t.Fatalf("after the sign-out: %q %q", tok, reason)
	}
	if tok, reason := b.token(t, "alice"); tok != "" || reason != "signed_out" {
		t.Fatalf("served a session that another replica had ended: %q %q", tok, reason)
	}
	key, sealed := session(t, "alice", time.Hour, 0)
	if err := a.store.Put(t.Context(), "acme", key, sealed); err != nil {
		t.Fatal(err)
	}
	if tok, reason := b.token(t, "alice"); tok != "stored-alice" {
		t.Fatalf("after a new sign-in: %q", reason)
	}
}

func TestDelegatedRefusalReasonIsKept(t *testing.T) {
	f := newFleet(t)
	f.release220("", "alice", -time.Minute)
	f.idp.refuse.Store(true)
	a, b := f.replica("", 5*time.Minute), f.replica("", 5*time.Minute)
	for i, r := range []replica{a, a, b, f.replica("", 5*time.Minute)} {
		if _, reason := r.token(t, "alice"); reason != "invalid_rapt" {
			t.Fatalf("call %d: %q", i+1, reason)
		}
	}
	if n := f.idp.calls.Load(); n != 1 {
		t.Fatalf("the refused grant was sent %d times", n)
	}
	key, sealed := session(t, "alice", time.Hour, 0)
	if err := a.store.Put(t.Context(), "acme", key, sealed); err != nil {
		t.Fatal(err)
	}
	if tok, reason := b.token(t, "alice"); tok != "stored-alice" {
		t.Fatalf("after a new sign-in: %q", reason)
	}
}

func TestDelegatedSignInRepairsAStorageMismatch(t *testing.T) {
	f := newFleet(t)
	f.release220("", "alice", time.Hour)
	r := f.replica("europe-west1", 5*time.Minute)
	for range 2 {
		if tok, reason := r.token(t, "alice"); tok != "" || reason != "session_storage_policy_mismatch" {
			t.Fatalf("%q %q", tok, reason)
		}
	}
	if calls := f.vault.since(); calls["DestroySecretVersion"] != 0 {
		t.Fatal("a changed setting destroyed a session")
	}
	if tok, reason := f.replica("", 5*time.Minute).token(t, "alice"); tok != "stored-alice" {
		t.Fatalf("the corrected setting did not restore the session: %q", reason)
	}
	key, sealed := session(t, "alice", time.Hour, 0)
	if err := r.store.Put(t.Context(), "acme", key, sealed); err != nil {
		t.Fatal(err)
	}
	if tok, reason := r.token(t, "alice"); tok != "stored-alice" {
		t.Fatalf("after a new sign-in: %q", reason)
	}
	f.vault.mu.Lock()
	defer f.vault.mu.Unlock()
	live := map[string]int{}
	for _, s := range f.vault.secrets {
		where := "automatic"
		if replicas := s.replication.GetUserManaged().GetReplicas(); len(replicas) == 1 {
			where = replicas[0].Location
		}
		for _, v := range s.versions {
			if v.State == pb.SecretVersion_ENABLED {
				live[where]++
			}
		}
	}
	if len(f.vault.secrets) != 2 || live["europe-west1"] != 1 || live["automatic"] != 0 {
		t.Fatalf("live versions by location: %v", live)
	}
}

// The records of a database that was copied from another project name versions
// that this deployment can neither read nor destroy.
func TestDelegatedSessionsOfAnotherProject(t *testing.T) {
	production := newFleet(t)
	r := production.replica("", 5*time.Minute)
	key, sealed := session(t, "alice", time.Hour, 0)
	for range 2 {
		if err := r.store.Put(t.Context(), "acme", key, sealed); err != nil {
			t.Fatal(err)
		}
	}
	all, err := production.records.List(t.Context(), identityplex.PendingStatePlatformTenant, identityplex.KindOAuthSession)
	if err != nil || len(all) != 1 {
		t.Fatal(len(all), err)
	}
	all[0].Spec = []byte(strings.ReplaceAll(string(all[0].Spec), "projects/"+project+"/", "projects/production/"))
	staging := newFleet(t)
	if _, err := staging.records.Put(t.Context(), all[0], 0); err != nil {
		t.Fatal(err)
	}
	copied := staging.replica("", 5*time.Minute)
	if tok, reason := copied.token(t, "alice"); tok != "" || reason != "session_required" {
		t.Fatalf("%q %q", tok, reason)
	}
	if err := copied.store.Put(t.Context(), "acme", key, sealed); err != nil {
		t.Fatal(err)
	}
	if tok, reason := copied.token(t, "alice"); tok != "stored-alice" {
		t.Fatalf("after a new sign-in: %q", reason)
	}
}

func TestDelegatedSessionEndedDuringARollback(t *testing.T) {
	f := newFleet(t)
	f.release220("", "alice", time.Hour)
	key, sealed := session(t, "alice", time.Hour, 0)
	store := f.replica("europe-west1", 5*time.Minute).store.(*connections.SecretManagerSessionStore)
	store.Now = func() time.Time { return time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) }
	if err := store.Put(t.Context(), "acme", key, sealed); err != nil {
		t.Fatal(err)
	}
	if tok, reason := f.replica("europe-west1", 5*time.Minute).token(t, "alice"); tok != "stored-alice" {
		t.Fatal(reason)
	}
	f.write220("", key, map[string]any{"version": "v1", "tenant_id": "acme", "key": key, "deleted": true})
	if tok, reason := f.replica("europe-west1", 5*time.Minute).token(t, "alice"); tok != "" || reason != "session_required" {
		t.Fatalf("%q %q", tok, reason)
	}
}

func TestDelegatedTokenAfterAnUpstream401(t *testing.T) {
	f := newFleet(t)
	f.release220("", "alice", time.Hour)
	r := f.replica("", 5*time.Minute)
	for i, want := range []string{"stored-alice", "access-1", "access-1"} {
		if tok, reason := r.token(t, "alice"); tok != want {
			t.Fatalf("call %d: %q %q, want %q", i+1, tok, reason, want)
		}
		r.EvictCachedAccessToken("acme", "alice", testProfile.ID)
	}
}

func TestDelegatedReadFailureKeepsTheRenewedToken(t *testing.T) {
	f := newFleet(t)
	f.release220("", "alice", -time.Minute)
	r := f.replica("", 0)
	if tok, reason := r.token(t, "alice"); tok != "access-1" {
		t.Fatal(reason)
	}
	f.vault.failWith("AccessSecretVersion", func() error { return status.Error(codes.Internal, "private detail") })
	if _, reason := r.token(t, "alice"); reason != "session_storage_unavailable" {
		t.Fatalf("reason %q", reason)
	}
	f.vault.failWith("AccessSecretVersion", nil)
	if tok, reason := r.token(t, "alice"); tok != "access-1" {
		t.Fatalf("%q %q", tok, reason)
	}
}
