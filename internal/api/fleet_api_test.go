package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type fleetCaller struct {
	tenant   string
	identity *models.WIFIdentity
	access   *models.ResolvedAccess
}

type fleetTenantKey struct{}

// fleetFx is a router over the real fleet handlers with a per-request
// identity map, a frozen clock and a deterministic random source.
type fleetFx struct {
	t       *testing.T
	h       *ConnectedHandler
	srv     *httptest.Server
	base    string
	store   *resources.MemoryStore
	ledger  *usageledger.MemoryStore
	callers map[string]fleetCaller

	mu  sync.Mutex
	now time.Time
	ctr int
}

func fleetDigest(c string) string { return strings.Repeat(c, 64) }
func fleetPrincipal(n int) string { return fmt.Sprintf("principal-%064x", n) }

const fleetCfgPath = "/Library/Application Support/aiplex/config.json"

func (f *fleetFx) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fleetFx) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func (f *fleetFx) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range p {
		f.ctr++
		p[i] = byte(f.ctr * 7)
	}
	return len(p), nil
}

func fleetUser(principal string, role models.IAMRole) fleetCaller {
	id := &models.WIFIdentity{PrincipalID: principal, IsWorkforce: true}
	return fleetCaller{identity: id, access: &models.ResolvedAccess{Identity: *id, Roles: []models.IAMRole{role}}}
}

func fleetDevice(principal string) fleetCaller {
	id := &models.WIFIdentity{PrincipalID: principal, IsWorkforce: false}
	return fleetCaller{identity: id, access: &models.ResolvedAccess{Identity: *id, Roles: []models.IAMRole{models.RoleViewer}}}
}

func newFleetFx(t *testing.T) *fleetFx {
	t.Helper()
	f := &fleetFx{t: t, now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC), store: resources.NewMemoryStore(), callers: map[string]fleetCaller{}}
	f.ledger = usageledger.NewMemoryStore(usageledger.WithClock(f.clock))
	h := &ConnectedHandler{Store: f.store, Ledger: usageledger.NewRecorder(f.ledger), fleetClock: f.clock, fleetRandom: f}
	h.Tenant = func(r *http.Request) (string, error) {
		tn, _ := r.Context().Value(fleetTenantKey{}).(string)
		return tn, nil
	}
	f.h = h
	for _, tn := range []string{"ta", "tb"} {
		add := func(name string, c fleetCaller) {
			c.tenant = tn
			f.callers[tn+"-"+name] = c
		}
		add("admin", fleetUser("admin-"+tn, models.RoleAdmin))
		add("op", fleetUser("op-"+tn, models.RoleDeployer))
		add("viewer", fleetUser("viewer-"+tn, models.RoleViewer))
		add("dev1", fleetUser("dev1-"+tn, models.RoleViewer))
		add("dev2", fleetUser("dev2-"+tn, models.RoleViewer))
		add("device1", fleetDevice(fleetPrincipal(1)))
		add("device2", fleetDevice(fleetPrincipal(2)))
		agent := fleetUser("agent-"+tn, models.RoleViewer)
		agent.identity.ActorID = "actor-1"
		add("agent", agent)
		// The shape of a device credential from an agent identity binding:
		// the bound workload is the principal, the agent registration the actor.
		bound := fleetDevice(fleetPrincipal(1))
		bound.identity.ActorID = "principal-" + strings.Repeat("ab", 32)
		add("device1-bound", bound)
		add("anon", fleetCaller{})
	}
	f.srv = httptest.NewServer(f.router(h))
	f.base = f.srv.URL
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fleetFx) router(h *ConnectedHandler) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			name := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			c, ok := f.callers[name]
			if !ok {
				http.Error(w, "unknown", http.StatusUnauthorized)
				return
			}
			ctx := context.WithValue(req.Context(), fleetTenantKey{}, c.tenant)
			if c.identity != nil {
				ctx = context.WithValue(ctx, keyWIFIdentity, c.identity)
				ctx = context.WithValue(ctx, keyWIFAccess, c.access)
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/v1", func(r chi.Router) { h.MountFleet(r) })
	return r
}

type fleetResp struct {
	status int
	header http.Header
	body   []byte
}

func (r fleetResp) code() string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.body, &e)
	return e.Code
}

func (r fleetResp) details() map[string]any {
	var e struct {
		Details map[string]any `json:"details"`
	}
	_ = json.Unmarshal(r.body, &e)
	return e.Details
}

func (r fleetResp) revision() uint64 {
	var rec struct {
		Revision uint64 `json:"revision"`
	}
	_ = json.Unmarshal(r.body, &rec)
	return rec.Revision
}

func (f *fleetFx) do(who, method, path string, body any, match string) fleetResp {
	f.t.Helper()
	r, err := f.doErr(who, method, path, body, match)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// doErr is do without t.Fatal, for use from goroutines.
func (f *fleetFx) doErr(who, method, path string, body any, match string) (fleetResp, error) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return fleetResp{}, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, f.base+"/api/v1/fleet"+path, rd)
	if err != nil {
		return fleetResp{}, err
	}
	req.Header.Set("Authorization", "Bearer "+who)
	if match != "" {
		req.Header.Set("If-Match", match)
	}
	res, err := f.srv.Client().Do(req)
	if err != nil {
		return fleetResp{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return fleetResp{status: res.StatusCode, header: res.Header, body: raw}, nil
}

// variant serves a handler with the same store, clock and random source but
// different settings, and points f.do at it until the returned func is called.
func (f *fleetFx) variant(mod func(*ConnectedHandler)) (restore func()) {
	h := &ConnectedHandler{Store: f.store, Ledger: f.h.Ledger, Tenant: f.h.Tenant, fleetClock: f.clock, fleetRandom: f}
	mod(h)
	srv := httptest.NewServer(f.router(h))
	old := f.base
	f.base = srv.URL
	return func() { f.base = old; srv.Close() }
}

func (f *fleetFx) want(r fleetResp, status int, code string) fleetResp {
	f.t.Helper()
	if r.status != status || r.code() != code {
		f.t.Fatalf("got %d %q (%s), want %d %q", r.status, r.code(), r.body, status, code)
	}
	return r
}

func rev(n uint64) string { return fmt.Sprint(n) }

func ringBody(id string, pct, devices, failed int) map[string]any {
	return map[string]any{"id": id, "gate": map[string]any{"min_verified_percent": pct, "min_verified_devices": devices, "max_failed_devices": failed}}
}

func rolloutBody(id string, rings ...string) map[string]any {
	return map[string]any{
		"id": id, "access_point": "eng",
		"bundles":           []map[string]any{{"os": "macos", "digest": fleetDigest("a"), "previous_digest": fleetDigest("b")}},
		"rings":             rings,
		"required_evidence": []string{"files", "sign_in", "inference"},
		"freshness":         map[string]any{"stale_after_seconds": 86400, "offline_after_seconds": 259200},
	}
}

func (f *fleetFx) seedAccessPoint(tenant, id string) {
	f.t.Helper()
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: AccessPointKind, ID: id, Spec: json.RawMessage(`{}`)}, 0); err != nil {
		f.t.Fatal(err)
	}
}

// setup seeds the access point and rings for tenant ta and creates rollout r1.
func (f *fleetFx) setup(rings ...string) {
	f.t.Helper()
	f.seedAccessPoint("ta", "eng")
	f.seedAccessPoint("tb", "eng")
	if len(rings) == 0 {
		rings = []string{"canary", "early"}
	}
	for _, id := range []string{"canary", "early", "broad"} {
		f.want(f.do("ta-admin", "PUT", "/rings/"+id, ringBody(id, 100, 1, 0), ""), 200, "")
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", rings...), ""), 200, "")
}

func (f *fleetFx) enroll(who string, principal int, ring string) string {
	f.t.Helper()
	r := f.do(who, "POST", "/devices", map[string]any{"principal_id": fleetPrincipal(principal), "ring": ring, "os": "macos"}, "")
	f.want(r, 201, "")
	var rec struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(r.body, &rec)
	return rec.ID
}

func (f *fleetFx) filesReceipt(id string, digest string) map[string]any {
	return map[string]any{
		"receipt_id": id, "kind": "files", "observed_at": f.clock(),
		"files": map[string]any{"stage": "verify", "digest": digest, "decisions": []map[string]any{{"path": fleetCfgPath, "action": "current"}}},
	}
}

func (f *fleetFx) presence(r fleetResp) string {
	f.t.Helper()
	var res fleet.ReceiptResult
	if err := json.Unmarshal(r.body, &res); err != nil || res.PresenceCode == "" {
		f.t.Fatalf("no presence code in %s", r.body)
	}
	return res.PresenceCode
}

func (f *fleetFx) developerReceipt(kind, id, device, code string, extra map[string]any) map[string]any {
	m := map[string]any{"receipt_id": id, "kind": kind, "observed_at": f.clock(), "device_id": device, "presence_code": code}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func signInBody() map[string]any {
	return map[string]any{"sign_in": map[string]any{"named_context_matches": true, "active_context_matches": true, "url_source": "context"}}
}

func (f *fleetFx) ledgerRecord(tenant, id, request, principal, ap, plane, source, status string, hooks *usageledger.HookSummary) {
	f.t.Helper()
	rec := usageledger.Record{ID: id, TenantID: tenant, StartedAt: f.clock(), FinishedAt: f.clock(), Plane: plane, PrincipalID: principal, RequestID: request, Source: source, Status: status, AccessPointID: ap, Hooks: hooks, Cost: usageledger.Cost{Basis: usageledger.BasisUnknown}}
	if err := f.ledger.Append(context.Background(), rec); err != nil {
		f.t.Fatal(err)
	}
}

// verifyDevice drives one device to verified: files converged, developer
// sign-in, and a verified managed exchange.
func (f *fleetFx) verifyDevice(deviceWho, devWho string, n int, id string) {
	f.t.Helper()
	tag := fmt.Sprintf("%s-%s", devWho, id)
	r := f.want(f.do(deviceWho, "POST", "/receipts", f.filesReceipt("files-"+tag, fleetDigest("a")), ""), 200, "")
	code := f.presence(r)
	f.advance(time.Minute)
	dev := f.callers[devWho]
	f.want(f.do(devWho, "POST", "/receipts", f.developerReceipt("sign_in", "sign-"+tag, id, code, signInBody()), ""), 200, "")
	f.ledgerRecord("ta", "led-"+tag, "req-"+tag, dev.identity.PrincipalID, "eng", usageledger.PlaneLLM, usageledger.SourceManaged, usageledger.StatusOK, nil)
	f.want(f.do(devWho, "POST", "/receipts", f.developerReceipt("inference", "inf-"+tag, id, code, map[string]any{"inference": map[string]any{"request_id": "req-" + tag, "harness": "claude-code"}}), ""), 200, "")
	_ = n
}

func TestFleetRingsCRUD(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	r := f.want(f.do("ta-admin", "PUT", "/rings/canary", ringBody("canary", 100, 1, 0), ""), 200, "")
	if r.header.Get("ETag") != `"1"` || r.revision() != 1 {
		t.Fatalf("etag %q rev %d", r.header.Get("ETag"), r.revision())
	}
	// Create-only conflicts, stale and missing revisions, invalid body.
	f.want(f.do("ta-admin", "PUT", "/rings/canary", ringBody("canary", 100, 1, 0), ""), 409, "REVISION_CONFLICT")
	f.want(f.do("ta-admin", "PUT", "/rings/canary", ringBody("canary", 50, 1, 0), rev(7)), 409, "REVISION_CONFLICT")
	r = f.want(f.do("ta-admin", "PUT", "/rings/canary", ringBody("canary", 50, 1, 0), rev(1)), 200, "")
	if r.revision() != 2 {
		t.Fatal(r.revision())
	}
	bad := f.want(f.do("ta-admin", "PUT", "/rings/canary", ringBody("other", 50, 1, 0), rev(2)), 400, "INVALID_SPEC")
	if bad.details()["field"] != "id" {
		t.Fatalf("details %v", bad.details())
	}
	f.want(f.do("ta-admin", "PUT", "/rings/canary", `{"id":"canary","gate":{"min_verified_percent":100,"min_verified_devices":1,"max_failed_devices":0},"extra":1}`, rev(2)), 400, "INVALID_SPEC")
	f.want(f.do("ta-admin", "PUT", "/rings/canary", strings.Repeat("x", fleetMaxBody+10), rev(2)), 400, "INVALID_SPEC")

	// Reads: operators only.
	f.want(f.do("ta-op", "GET", "/rings/canary", nil, ""), 200, "")
	f.want(f.do("ta-viewer", "GET", "/rings", nil, ""), 403, "FORBIDDEN")
	f.want(f.do("ta-op", "PUT", "/rings/canary", ringBody("canary", 50, 1, 0), rev(2)), 403, "FORBIDDEN")
	list := f.want(f.do("ta-op", "GET", "/rings", nil, ""), 200, "")
	var recs []resources.Record
	if json.Unmarshal(list.body, &recs) != nil || len(recs) != 1 {
		t.Fatalf("list %s", list.body)
	}
	empty := f.do("tb-op", "GET", "/rings", nil, "")
	if strings.TrimSpace(string(empty.body)) != "[]" {
		t.Fatalf("empty list %s", empty.body)
	}
	paged := f.want(f.do("ta-op", "GET", "/rings?limit=1", nil, ""), 200, "")
	if !strings.Contains(string(paged.body), `"records"`) {
		t.Fatalf("paged %s", paged.body)
	}

	// Delete: revision required, ring in use, then success.
	f.want(f.do("ta-admin", "DELETE", "/rings/canary", nil, ""), 428, "REVISION_REQUIRED")
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary"), ""), 200, "")
	f.want(f.do("ta-admin", "DELETE", "/rings/canary", nil, rev(2)), 409, "FLEET_RING_NOT_RETIRED")
	retired := ringBody("canary", 50, 1, 0)
	retired["retired"] = true
	f.want(f.do("ta-admin", "PUT", "/rings/canary", retired, rev(2)), 200, "")
	f.want(f.do("ta-admin", "DELETE", "/rings/canary", nil, rev(3)), 409, "FLEET_RING_IN_USE")
	f.want(f.do("ta-admin", "DELETE", "/rings/nothere", nil, rev(1)), 404, "NOT_FOUND")
	f.want(f.do("ta-admin", "PUT", "/rings/early", ringBody("early", 100, 1, 0), ""), 200, "")
	early := ringBody("early", 100, 1, 0)
	early["retired"] = true
	f.want(f.do("ta-admin", "PUT", "/rings/early", early, rev(1)), 200, "")
	if r := f.do("ta-admin", "DELETE", "/rings/early", nil, rev(2)); r.status != 204 {
		t.Fatalf("delete early %d %s", r.status, r.body)
	}
	f.want(f.do("ta-admin", "GET", "/rings/early", nil, ""), 404, "NOT_FOUND")
}

func TestFleetRolloutLifecycle(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	for _, id := range []string{"canary", "early"} {
		f.want(f.do("ta-admin", "PUT", "/rings/"+id, ringBody(id, 100, 1, 0), ""), 200, "")
	}
	// Missing ring and missing access point.
	r := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "ghost"), ""), 400, "INVALID_SPEC")
	if r.details()["field"] != "rings[1]" {
		t.Fatalf("%v", r.details())
	}
	body := rolloutBody("r1", "canary")
	body["access_point"] = "nope"
	r = f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, ""), 400, "INVALID_SPEC")
	if r.details()["field"] != "access_point" {
		t.Fatalf("%v", r.details())
	}
	// A body carrying status is refused.
	body = rolloutBody("r1", "canary")
	body["status"] = map[string]any{"state": "completed", "stage": 0, "decisions": []any{}}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, ""), 400, "INVALID_SPEC")

	// Create.
	r = f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary"), ""), 200, "")
	var rec struct {
		Revision uint64        `json:"revision"`
		Spec     fleet.Rollout `json:"spec"`
	}
	_ = json.Unmarshal(r.body, &rec)
	if rec.Spec.Status == nil || rec.Spec.Status.State != fleet.StateActive || len(rec.Spec.Status.Decisions) != 2 || rec.Spec.Status.Decisions[1].Action != fleet.ActionActivate || rec.Spec.Status.Decisions[0].PrincipalID != "admin-ta" {
		t.Fatalf("%s", r.body)
	}
	// Repeating a finished create returns it unchanged; a different body is
	// refused; immutable change refused; display name accepted.
	again := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary"), ""), 200, "")
	if again.revision() != rec.Revision {
		t.Fatalf("retry revision %d, want %d", again.revision(), rec.Revision)
	}
	imm := rolloutBody("r1", "canary", "early")
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", imm, rev(2)), 409, "FLEET_ROLLOUT_IMMUTABLE")
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary"), rev(9)), 409, "REVISION_CONFLICT")
	f.want(f.do("ta-admin", "PUT", "/rollouts/nothere", rolloutBody("nothere", "canary"), rev(1)), 404, "NOT_FOUND")
	named := rolloutBody("r1", "canary")
	named["display_name"] = "December"
	r = f.want(f.do("ta-admin", "PUT", "/rollouts/r1", named, rev(2)), 200, "")
	if r.revision() != 3 || !strings.Contains(string(r.body), `"December"`) || !strings.Contains(string(r.body), `"decisions"`) {
		t.Fatalf("%s", r.body)
	}

	// Overlap: another rollout over the same ring and OS.
	r = f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary", "early"), ""), 409, "FLEET_ROLLOUT_OVERLAP")
	if r.details()["ring"] != "canary" || r.details()["os"] != "macos" {
		t.Fatalf("%v", r.details())
	}
	// The failed create released nothing it did not create and left no claim for r2 on early.
	if _, err := f.store.Get(context.Background(), "ta", fleet.KindClaim, fleet.ClaimID("early", "macos")); err == nil {
		t.Fatal("overlap left a claim behind")
	}

	// Delete of an active rollout is refused.
	f.want(f.do("ta-admin", "DELETE", "/rollouts/r1", nil, ""), 428, "REVISION_REQUIRED")
	f.want(f.do("ta-admin", "DELETE", "/rollouts/r1", nil, rev(3)), 409, "FLEET_ROLLOUT_ACTIVE")

	// Status needs an operator.
	f.want(f.do("ta-viewer", "GET", "/rollouts/r1/status", nil, ""), 403, "FORBIDDEN")
	f.want(f.do("ta-device1", "GET", "/rollouts/r1/status", nil, ""), 403, "FORBIDDEN")
	st := f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
	if st.header.Get("Cache-Control") != "no-store" {
		t.Fatal("status must not be cached")
	}

	// Complete r1 (one ring: last stage) with an override, then r2 takes over the claim.
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "complete", "reason": "done", "override_gate": true}, rev(3)), 200, "")
	f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary", "early"), ""), 200, "")
	// Deleting the completed r1 must not release r2's claim.
	f.want(f.do("ta-admin", "GET", "/rollouts/r1", nil, ""), 200, "")
	if r := f.do("ta-admin", "DELETE", "/rollouts/r1", nil, rev(4)); r.status != 204 {
		t.Fatalf("delete %d %s", r.status, r.body)
	}
	c, err := f.store.Get(context.Background(), "ta", fleet.KindClaim, fleet.ClaimID("canary", "macos"))
	if err != nil || !strings.Contains(string(c.Spec), `"r2"`) {
		t.Fatalf("claim %v %v", c, err)
	}
	// Tenant B sees none of it.
	f.want(f.do("tb-admin", "GET", "/rollouts/r2", nil, ""), 404, "NOT_FOUND")
	if b := f.do("tb-op", "GET", "/rollouts", nil, ""); strings.TrimSpace(string(b.body)) != "[]" {
		t.Fatalf("%s", b.body)
	}
}

func TestFleetDevices(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	id := f.enroll("ta-admin", 1, "canary")
	if id != fleet.DeviceID("ta", fleetPrincipal(1)) {
		t.Fatalf("id %s", id)
	}
	f.want(f.do("ta-admin", "POST", "/devices", map[string]any{"principal_id": fleetPrincipal(1), "ring": "canary", "os": "macos"}, ""), 409, "FLEET_DEVICE_ALREADY_ENROLLED")
	r := f.want(f.do("ta-admin", "POST", "/devices", map[string]any{"principal_id": fleetPrincipal(2), "ring": "ghost", "os": "macos"}, ""), 400, "INVALID_SPEC")
	if r.details()["field"] != "ring" {
		t.Fatalf("%v", r.details())
	}
	f.want(f.do("ta-op", "POST", "/devices", map[string]any{"principal_id": fleetPrincipal(2), "ring": "canary", "os": "macos"}, ""), 403, "FORBIDDEN")
	f.want(f.do("ta-admin", "POST", "/devices", map[string]any{"principal_id": "alice@example.com", "ring": "canary", "os": "macos"}, ""), 400, "INVALID_SPEC")

	// Detail includes the rollout and never presence or recent receipts.
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, "")
	d := f.want(f.do("ta-op", "GET", "/devices/"+id, nil, ""), 200, "")
	for _, banned := range []string{`"presence"`, `"recent"`, `"sha256"`, "fpc_"} {
		if strings.Contains(string(d.body), banned) {
			t.Fatalf("device detail leaks %s: %s", banned, d.body)
		}
	}
	var detail struct {
		RolloutID string             `json:"rollout_id"`
		Report    fleet.DeviceReport `json:"report"`
	}
	_ = json.Unmarshal(d.body, &detail)
	if detail.RolloutID != "r1" || detail.Report.DeviceID != id || detail.Report.ExpectedDigest != fleetDigest("a") {
		t.Fatalf("%s", d.body)
	}
	f.want(f.do("ta-viewer", "GET", "/devices/"+id, nil, ""), 403, "FORBIDDEN")
	f.want(f.do("tb-admin", "GET", "/devices/"+id, nil, ""), 404, "NOT_FOUND")
	if b := f.do("tb-op", "GET", "/devices", nil, ""); strings.TrimSpace(string(b.body)) != "[]" {
		t.Fatalf("%s", b.body)
	}

	// Update ring (principal kept), stale and missing revisions.
	f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "early", "os": "macos"}, ""), 428, "REVISION_REQUIRED")
	f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "early", "os": "macos"}, rev(9)), 409, "REVISION_CONFLICT")
	f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "ghost", "os": "macos"}, rev(1)), 400, "INVALID_SPEC")
	u := f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "early", "os": "macos"}, rev(1)), 200, "")
	var rec struct {
		Spec fleet.Device `json:"spec"`
	}
	_ = json.Unmarshal(u.body, &rec)
	if rec.Spec.Ring != "early" || rec.Spec.PrincipalID != fleetPrincipal(1) || rec.Spec.EnrolledBy != "admin-ta" {
		t.Fatalf("%s", u.body)
	}

	// Delete removes the evidence.
	if _, err := f.store.Get(context.Background(), "ta", fleet.KindEvidence, id); err != nil {
		t.Fatal("evidence missing", err)
	}
	f.want(f.do("ta-admin", "DELETE", "/devices/"+id, nil, ""), 428, "REVISION_REQUIRED")
	if r := f.do("ta-admin", "DELETE", "/devices/"+id, nil, rev(2)); r.status != 204 {
		t.Fatalf("delete %d %s", r.status, r.body)
	}
	if _, err := f.store.Get(context.Background(), "ta", fleet.KindEvidence, id); err == nil {
		t.Fatal("evidence survived device delete")
	}
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0002", fleetDigest("a")), ""), 403, "FLEET_DEVICE_NOT_ENROLLED")
}

func TestFleetDecisions(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early", "broad")
	id1 := f.enroll("ta-admin", 1, "canary")

	decide := func(who string, ifm string, body map[string]any) fleetResp {
		return f.do(who, "POST", "/rollouts/r1/decisions", body, ifm)
	}
	promote := map[string]any{"action": "promote", "reason": "go"}

	f.want(decide("ta-admin", "", promote), 428, "REVISION_REQUIRED")
	f.want(decide("ta-admin", rev(9), promote), 409, "REVISION_CONFLICT")
	f.want(decide("ta-op", rev(2), promote), 403, "FORBIDDEN")
	f.want(decide("ta-admin", rev(2), map[string]any{"action": "promote"}), 400, "FLEET_DECISION_INVALID")
	f.want(decide("ta-admin", rev(2), map[string]any{"action": "explode", "reason": "x"}), 400, "FLEET_DECISION_INVALID")

	// Gate unmet: the canary device has not reported anything.
	g := f.want(decide("ta-admin", rev(2), promote), 409, "FLEET_GATE_UNMET")
	gate, _ := g.details()["gate"].(map[string]any)
	if gate == nil || gate["met"] != false {
		t.Fatalf("gate details %v", g.details())
	}
	// Override is recorded.
	r := f.want(decide("ta-admin", rev(2), map[string]any{"action": "promote", "reason": "ship it", "override_gate": true}), 200, "")
	var res fleet.DecisionResult
	_ = json.Unmarshal(r.body, &res)
	if res.Revision != 3 || r.header.Get("ETag") != `"3"` || !res.Decision.GateOverridden || res.Decision.Gate == nil || res.Rollout.Status.Stage != 1 || res.Decision.PrincipalID != "admin-ta" {
		t.Fatalf("%s", r.body)
	}

	// Pause, invalid resume path, resume.
	f.want(decide("ta-admin", rev(3), map[string]any{"action": "pause", "reason": "lunch"}), 200, "")
	bad := f.want(decide("ta-admin", rev(4), promote), 409, "FLEET_TRANSITION_INVALID")
	if bad.details()["state"] != "paused" || bad.details()["action"] != "promote" {
		t.Fatalf("%v", bad.details())
	}
	f.want(decide("ta-admin", rev(4), map[string]any{"action": "resume", "reason": "back"}), 200, "")

	// A verified canary device passes the gate for a real promote.
	f.verifyDevice("ta-device1", "ta-dev1", 1, id1)
	st := f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
	var rep fleet.RolloutReport
	_ = json.Unmarshal(st.body, &rep)
	if rep.Rings[0].Counts.Verified != 1 || rep.Rings[0].GateMet == nil || !*rep.Rings[0].GateMet || rep.Truncated {
		t.Fatalf("%s", st.body)
	}
	// Early ring has no devices, so its gate stays unmet at promote to broad.
	f.want(decide("ta-admin", rev(5), promote), 409, "FLEET_GATE_UNMET")

	// Rollback with a previous digest; notice is attached.
	r = f.want(decide("ta-admin", rev(5), map[string]any{"action": "rollback", "reason": "bad"}), 200, "")
	res = fleet.DecisionResult{}
	_ = json.Unmarshal(r.body, &res)
	if len(res.Notices) != 1 || res.Notices[0] != fleet.RollbackNotice || res.Rollout.Status.State != fleet.StateRollingBack {
		t.Fatalf("%s", r.body)
	}
	// Gate for completing the rollback: devices must report the previous digest.
	f.want(decide("ta-admin", rev(6), map[string]any{"action": "complete", "reason": "done"}), 409, "FLEET_GATE_UNMET")
	f.advance(time.Minute)
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-prev", fleetDigest("b")), ""), 200, "")
	r = f.want(decide("ta-admin", rev(6), map[string]any{"action": "complete", "reason": "done"}), 200, "")
	res = fleet.DecisionResult{}
	_ = json.Unmarshal(r.body, &res)
	if res.Rollout.Status.State != fleet.StateRolledBack {
		t.Fatalf("%s", r.body)
	}
	// Terminal rollout accepts nothing.
	f.want(decide("ta-admin", rev(7), map[string]any{"action": "resume", "reason": "x"}), 409, "FLEET_TRANSITION_INVALID")
	// The audit trail is in the record.
	got := f.want(f.do("ta-op", "GET", "/rollouts/r1", nil, ""), 200, "")
	if n := strings.Count(string(got.body), `"action"`); n != 7 {
		t.Fatalf("decisions recorded: %d in %s", n, got.body)
	}
}

func TestFleetRollbackUnavailableWithoutPreviousDigest(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	b := rolloutBody("r9", "early")
	b["bundles"] = []map[string]any{{"os": "macos", "digest": fleetDigest("c")}}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r9", b, ""), 200, "")
	f.want(f.do("ta-admin", "POST", "/rollouts/r9/decisions", map[string]any{"action": "rollback", "reason": "x"}, rev(2)), 409, "FLEET_ROLLBACK_UNAVAILABLE")
}

func TestFleetPromoteAcrossRings(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early", "broad")
	id1 := f.enroll("ta-admin", 1, "canary")
	id2 := f.enroll("ta-admin", 2, "early")
	f.verifyDevice("ta-device1", "ta-dev1", 1, id1)
	r := f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "promote", "reason": "canary ok"}, rev(2)), 200, "")
	var res fleet.DecisionResult
	_ = json.Unmarshal(r.body, &res)
	if res.Rollout.Status.Stage != 1 || res.Decision.GateOverridden {
		t.Fatalf("%s", r.body)
	}
	f.verifyDevice("ta-device2", "ta-dev2", 2, id2)
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "promote", "reason": "early ok"}, rev(3)), 200, "")
}

func TestFleetTruncatedWalkFailsClosed(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	id1 := f.enroll("ta-admin", 1, "canary")
	f.enroll("ta-admin", 2, "canary")
	f.verifyDevice("ta-device1", "ta-dev1", 1, id1)
	f.verifyDevice("ta-device2", "ta-dev2", 2, fleet.DeviceID("ta", fleetPrincipal(2)))

	// Untruncated, both canary devices are verified and promote works.
	st := f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
	var rep fleet.RolloutReport
	_ = json.Unmarshal(st.body, &rep)
	if rep.Truncated || rep.Rings[0].GateMet == nil || !*rep.Rings[0].GateMet {
		t.Fatalf("%s", st.body)
	}

	old := fleetScanLimit
	fleetScanLimit = 1
	defer func() { fleetScanLimit = old }()
	st = f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
	rep = fleet.RolloutReport{}
	_ = json.Unmarshal(st.body, &rep)
	if !rep.Truncated {
		t.Fatalf("report not truncated: %s", st.body)
	}
	for _, rr := range rep.Rings {
		if rr.GateMet != nil && *rr.GateMet {
			t.Fatalf("a truncated report opened a gate: %s", st.body)
		}
	}
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "promote", "reason": "go"}, rev(2)), 409, "FLEET_GATE_UNMET")
	fleetScanLimit = old
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "promote", "reason": "go"}, rev(2)), 200, "")
}
