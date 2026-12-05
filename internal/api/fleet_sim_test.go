package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Device behaviors in the simulation. Every behavior is assigned by device
// index in simAssignA and simAssignB, and the expected counts at each step are
// computed from those tables.
const (
	bhNormal    = "normal"      // files, sign-in, managed model call, inference
	bhPreconf   = "preconf"     // files verify reports a conflict action
	bhShadow    = "shadow"      // sign-in reports a shadowed named context
	bhOffline   = "offline"     // reports once, 80 hours before the others
	bhStale     = "stale"       // reports once, 30 hours before the others
	bhNever     = "never"       // never reports
	bhChanged   = "changed"     // plan shows install, then verify shows conflict
	bhMCP       = "mcp"         // reports a managed MCP call as inference
	bhReported  = "reported"    // reports a client-reported span as inference
	bhPolicyOK  = "policy_deny" // normal, plus a content-policy rehearsal that a hook denied
	bhPolicyNot = "policy_not"  // normal, plus a content-policy receipt for an allowed exchange
	bhOrder     = "out_of_order"
)

type simDev struct {
	tenant, ring, behavior string
	idx                    int
	principal, id          string
	binding                string
	deviceWho, devWho      string
	devPrincipal           string
	code                   string
	request                string // the managed exchange's X-Aiplex-Request-Id
	policyRequest          string
}

type simExp struct {
	state fleet.State
	files bool // files evidence is reported on the expected bundle
}

type sim struct {
	t       *testing.T
	h       *ConnectedHandler
	srv     *httptest.Server
	ledger  *usageledger.MemoryStore
	callers map[string]fleetCaller
	offset  atomic.Int64
	recSeq  atomic.Int64

	sent, replays, notApplied, rejected atomic.Int64

	devs []*simDev
	exp  map[*simDev]simExp

	// store is the real store under the hook that lets a phase fail or pause
	// a write; see simPutHook.
	store   resources.Store
	putHook atomic.Pointer[simPutHook]
	delHook atomic.Pointer[simDeleteHook]

	// pilot are the devices of the crash-recovery scenario. They are not
	// part of the 100 and not in devs.
	pilot []*simDev

	conds simConditions

	tallyMu  sync.Mutex
	refusals map[string]int // response error code of every refused call
	claims   map[string]int // content-policy rehearsal results
	counters map[string]int // re-enrollments, resumes, laptops
}

func (s *sim) clock() time.Time { return time.Now().UTC().Add(time.Duration(s.offset.Load())) }

func (s *sim) call(who, method, path string, body any, ifMatch string, headers ...string) (fleetResp, error) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return fleetResp{}, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, s.srv.URL+path, rd)
	if err != nil {
		return fleetResp{}, err
	}
	req.Header.Set("Authorization", "Bearer "+who)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := s.srv.Client().Do(req)
	if err != nil {
		return fleetResp{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return fleetResp{status: res.StatusCode, header: res.Header, body: raw}, nil
}

// expect fails the test (without stopping it, so it is safe from goroutines)
// unless the response has the status and error code.
func (s *sim) expect(what string, r fleetResp, err error, status int, code string) fleetResp {
	s.t.Helper()
	if err != nil {
		s.t.Errorf("%s: %v", what, err)
		return r
	}
	if r.status != status || r.code() != code {
		s.t.Errorf("%s: got %d %q (%s), want %d %q", what, r.status, r.code(), r.body, status, code)
	}
	if r.status >= 400 {
		s.count(s.refusals, r.code())
	}
	return r
}

func (s *sim) count(m map[string]int, key string) {
	s.tallyMu.Lock()
	m[key]++
	s.tallyMu.Unlock()
}

func (s *sim) fleetCall(what, who, method, path string, body any, ifMatch string, status int, code string) fleetResp {
	s.t.Helper()
	r, err := s.call(who, method, "/api/v1/fleet"+path, body, ifMatch)
	return s.expect(what, r, err, status, code)
}

// receipt posts a receipt and decodes the result of an accepted one.
func (s *sim) receipt(what, who string, body map[string]any, status int, code string) fleet.ReceiptResult {
	s.t.Helper()
	s.sent.Add(1)
	r, err := s.call(who, "POST", "/api/v1/fleet/receipts", body, "")
	s.expect(what, r, err, status, code)
	var res fleet.ReceiptResult
	if status != 200 {
		s.rejected.Add(1)
		return res
	}
	if err == nil && json.Unmarshal(r.body, &res) != nil {
		s.t.Errorf("%s: undecodable result %s", what, r.body)
	}
	if res.Replayed {
		s.replays.Add(1)
	} else if !res.Applied {
		s.notApplied.Add(1)
	}
	return res
}

const (
	simCfgPath      = "/etc/aiplex/config.json"
	simSettingsPath = "/etc/claude-code/managed-settings.json"
)

func (s *sim) filesBody(id string, at time.Time, stage, digest, action string) map[string]any {
	return map[string]any{
		"receipt_id": id, "kind": "files", "observed_at": at,
		"files": map[string]any{"stage": stage, "digest": digest, "decisions": []map[string]any{
			{"path": simCfgPath, "action": action}, {"path": simSettingsPath, "action": action}}},
	}
}

func (s *sim) devBody(d *simDev, kind, id string, extra map[string]any) map[string]any {
	m := map[string]any{"receipt_id": id, "kind": kind, "observed_at": s.clock(), "device_id": d.id, "presence_code": d.code}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func (d *simDev) rid(label string) string {
	return fmt.Sprintf("sim-%s-%03d-%s", d.tenant, d.idx, label)
}

func (d *simDev) is(bs ...string) bool {
	for _, b := range bs {
		if d.behavior == b {
			return true
		}
	}
	return false
}

// managed is a device whose developer makes a real model call.
func (d *simDev) managed() bool {
	return d.is(bhNormal, bhOrder, bhPolicyOK, bhPolicyNot)
}

// Assignment tables, by device index within the tenant.
func simAssignA(i int) (ring, behavior string) {
	switch {
	case i < 10:
		ring = "canary"
	case i < 30:
		ring = "early"
	default:
		ring = "broad"
	}
	switch i {
	case 0, 1, 2, 10, 11:
		return ring, bhPreconf
	case 12, 30, 31, 32:
		return ring, bhShadow
	case 13, 14, 33, 34, 35:
		return ring, bhOffline
	case 36, 37:
		return ring, bhStale
	case 15, 38, 39:
		return ring, bhNever
	case 16, 17, 40:
		return ring, bhChanged
	case 41, 42:
		return ring, bhMCP
	case 43, 44:
		return ring, bhReported
	case 45, 46:
		return ring, bhPolicyOK
	case 47:
		return ring, bhPolicyNot
	case 3, 4, 5, 18, 19, 48, 49, 50:
		return ring, bhOrder
	}
	return ring, bhNormal
}

func simAssignB(i int) (ring, behavior string) {
	switch i {
	case 0, 1:
		return "all", bhNever
	case 2:
		return "all", bhShadow
	case 3:
		return "all", bhPreconf
	case 4:
		return "all", bhOffline
	}
	return "all", bhNormal
}

// phase1 is the expected state of a device after its first reports, when
// canary (A) or the only ring (B) expects the desired bundle and the other
// rings still expect the previous one.
func phase1(b string) simExp {
	switch b {
	case bhNormal, bhOrder, bhPolicyOK, bhPolicyNot:
		return simExp{fleet.StateVerified, true}
	case bhPreconf, bhChanged:
		return simExp{fleet.StateConflict, false}
	case bhShadow, bhMCP, bhReported:
		return simExp{fleet.StateFailed, true}
	case bhOffline:
		return simExp{fleet.StateOffline, false}
	case bhStale:
		return simExp{fleet.StateStale, false}
	}
	return simExp{fleet.StateUnknown, false}
}

func (s *sim) of(tenant, ring string) []*simDev {
	var out []*simDev
	for _, d := range s.devs {
		if d.tenant == tenant && (ring == "" || d.ring == ring) {
			out = append(out, d)
		}
	}
	return out
}

func (s *sim) pick(tenant string, lo, hi int) []*simDev {
	var out []*simDev
	for _, d := range s.of(tenant, "") {
		if d.idx >= lo && d.idx <= hi {
			out = append(out, d)
		}
	}
	return out
}

func (s *sim) set(devs []*simDev, state fleet.State, files bool) {
	for _, d := range devs {
		s.exp[d] = simExp{state, files}
	}
}

// expected sums the per-device expectations of one ring into counts.
func (s *sim) expected(tenant, ring string) fleet.Counts {
	var c fleet.Counts
	for _, d := range s.of(tenant, ring) {
		e := s.exp[d]
		c.Devices++
		switch e.state {
		case fleet.StateVerified:
			c.Verified++
		case fleet.StatePending:
			c.Pending++
		case fleet.StateConflict:
			c.Conflict++
		case fleet.StateFailed:
			c.Failed++
		case fleet.StateStale:
			c.Stale++
		case fleet.StateOffline:
			c.Offline++
		case fleet.StateUnknown:
			c.Unknown++
		}
		if e.files {
			c.FilesReported++
		}
	}
	return c
}

func (s *sim) status(tenant string) fleet.RolloutReport {
	s.t.Helper()
	who, id := "a-admin", "claude-code-a"
	if tenant == "B" {
		who, id = "b-admin", "claude-code-b"
	}
	r := s.fleetCall("status "+tenant, who, "GET", "/rollouts/"+id+"/status", nil, "", 200, "")
	var rep fleet.RolloutReport
	if err := json.Unmarshal(r.body, &rep); err != nil {
		s.t.Fatal(err, string(r.body))
	}
	return rep
}

func (s *sim) rings(tenant string) []string {
	if tenant == "B" {
		return []string{"all"}
	}
	return []string{"canary", "early", "broad"}
}

// checkCounts compares a status report to the expectations ring by ring.
func (s *sim) checkCounts(step, tenant string) fleet.RolloutReport {
	s.t.Helper()
	rep := s.status(tenant)
	if rep.Truncated {
		s.t.Errorf("%s %s: report truncated", step, tenant)
	}
	byRing := map[string]fleet.Counts{}
	for _, rr := range rep.Rings {
		byRing[rr.Ring] = rr.Counts
	}
	for _, ring := range s.rings(tenant) {
		if want, got := s.expected(tenant, ring), byRing[ring]; want != got {
			s.t.Errorf("%s: tenant %s ring %s counts\n got  %+v\n want %+v", step, tenant, ring, got, want)
		}
	}
	return rep
}

func (s *sim) deviceReports(rep fleet.RolloutReport) map[string]fleet.DeviceReport {
	out := map[string]fleet.DeviceReport{}
	for _, d := range rep.Devices {
		out[d.DeviceID] = d
	}
	return out
}

// each runs fn for every device with at most 16 in flight.
func (s *sim) each(devs []*simDev, fn func(*simDev)) {
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, d := range devs {
		wg.Add(1)
		sem <- struct{}{}
		go func(d *simDev) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(d)
		}(d)
	}
	wg.Wait()
}

func (s *sim) desired(d *simDev) string {
	if d.tenant == "B" {
		return fleetDigest("c")
	}
	return fleetDigest("a")
}

func (s *sim) previous(d *simDev) string {
	if d.tenant == "B" {
		return fleetDigest("d")
	}
	return fleetDigest("b")
}

// phase1Digest is the digest a device is expected to report at the start:
// canary and tenant B's ring receive the desired bundle, other rings the previous.
func (s *sim) phase1Digest(d *simDev) string {
	if d.tenant == "B" || d.ring == "canary" {
		return s.desired(d)
	}
	return s.previous(d)
}

// deviceFiles sends the device's first files report: verify, then its
// replay, then any out-of-order or plan-first variant.
func (s *sim) deviceFiles(d *simDev) {
	digest := s.phase1Digest(d)
	action := fleet.FileCurrent
	if d.is(bhPreconf, bhChanged) {
		action = fleet.FileConflict
	}
	if d.is(bhChanged) {
		plan := s.filesBody(d.rid("plan"), s.clock(), fleet.StagePlan, digest, fleet.FileInstall)
		res := s.receipt(d.rid("plan"), d.deviceWho, plan, 200, "")
		if !res.Applied || res.Outcome != fleet.OutcomePending {
			s.t.Errorf("%s plan: %+v", d.rid(""), res)
		}
		d.code = res.PresenceCode
	}
	verify := s.filesBody(d.rid("verify"), s.clock(), fleet.StageVerify, digest, action)
	want := fleet.OutcomeConverged
	if action == fleet.FileConflict {
		want = fleet.OutcomeConflict
	}
	res := s.receipt(d.rid("verify"), d.deviceWho, verify, 200, "")
	if !res.Applied || res.Replayed || res.Outcome != want || res.PresenceCode == "" {
		s.t.Errorf("%s verify: %+v want %s", d.rid(""), res, want)
	}
	d.code = res.PresenceCode
	// Every device sends the same receipt again: nothing changes.
	dup := s.receipt(d.rid("replay"), d.deviceWho, verify, 200, "")
	if !dup.Replayed || dup.Outcome != res.Outcome || dup.PresenceCode == "" {
		s.t.Errorf("%s replay: %+v", d.rid(""), dup)
	}
	d.code = dup.PresenceCode
	if d.is(bhOrder) {
		// An older plan receipt after the verify is acknowledged and ignored.
		old := s.filesBody(d.rid("older"), s.clock().Add(-time.Hour), fleet.StagePlan, digest, fleet.FileInstall)
		o := s.receipt(d.rid("older"), d.deviceWho, old, 200, "")
		if o.Applied || o.Replayed {
			s.t.Errorf("%s out-of-order plan was applied: %+v", d.rid(""), o)
		}
		if o.PresenceCode != "" {
			d.code = o.PresenceCode
		}
	}
}

func (s *sim) signIn(d *simDev) {
	named := !d.is(bhShadow)
	body := s.devBody(d, "sign_in", d.rid("signin"), map[string]any{"sign_in": map[string]any{
		"named_context_matches": named, "active_context_matches": true, "url_source": "context"}})
	res := s.receipt(d.rid("signin"), d.devWho, body, 200, "")
	if named && (res.Outcome != fleet.OutcomeSignedIn || !res.Applied) {
		s.t.Errorf("%s sign-in: %+v", d.rid(""), res)
	}
	if !named && (res.Outcome != fleet.OutcomeContextMismatch || res.Reason != fleet.ReasonContextShadowed) {
		s.t.Errorf("%s shadowed sign-in: %+v", d.rid(""), res)
	}
}

// modelCall makes a real managed chat completion through access point ide as
// the developer and returns the request ID the access point reports.
func (s *sim) modelCall(d *simDev) string {
	r, err := s.call(d.devWho, "POST", "/ap/ide/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"ping"}]}`, "")
	if err != nil || r.status != 200 {
		s.t.Errorf("%s model call: %v %d %s", d.rid(""), err, r.status, r.body)
		return ""
	}
	id := r.header.Get(AccessPointRequestIDHeader)
	if id == "" {
		s.t.Errorf("%s: access point returned no request ID", d.rid(""))
	}
	return id
}

func (s *sim) seedRecord(tenant, request, principal, plane, source, status string, hooks *usageledger.HookSummary) {
	s.seedRecordAttempts(tenant, request, principal, plane, source, status, hooks, 0)
}

// seedRecordAttempts is seedRecord for an exchange with that many attempts.
func (s *sim) seedRecordAttempts(tenant, request, principal, plane, source, status string, hooks *usageledger.HookSummary, attempts int) {
	rec := usageledger.Record{ID: fmt.Sprintf("sim-led-%06d", s.recSeq.Add(1)), TenantID: tenant, StartedAt: s.clock(), FinishedAt: s.clock(), Plane: plane,
		PrincipalID: principal, RequestID: request, Source: source, Status: status, AccessPointID: "ide", Hooks: hooks, Cost: usageledger.Cost{Basis: usageledger.BasisUnknown}}
	for i := 0; i < attempts; i++ {
		rec.Attempts = append(rec.Attempts, usageledger.Attempt{Outcome: "ok"})
	}
	if err := s.ledger.Append(context.Background(), rec); err != nil {
		s.t.Errorf("seed ledger: %v", err)
	}
}

func (s *sim) tenantID(d *simDev) string {
	if d.tenant == "B" {
		return "other"
	}
	return "tenant"
}

func (s *sim) exchange(d *simDev, kind, label, request string) fleet.ReceiptResult {
	member := "inference"
	if kind == "content_policy" {
		member = "content_policy"
	}
	body := s.devBody(d, kind, d.rid(label), map[string]any{member: map[string]any{"request_id": request, "harness": "claude-code"}})
	return s.receipt(d.rid(label), d.devWho, body, 200, "")
}

// inference sends the inference receipt appropriate to the device behavior
// and the content-policy receipts.
func (s *sim) inference(d *simDev) {
	var res fleet.ReceiptResult
	switch d.behavior {
	case bhMCP:
		res = s.exchange(d, "inference", "inf", d.request)
		if res.Outcome != fleet.OutcomeUnverified || res.Reason != fleet.ReasonWrongPlane {
			s.t.Errorf("%s mcp inference: %+v", d.rid(""), res)
		}
	case bhReported:
		res = s.exchange(d, "inference", "inf", d.request)
		if res.Outcome != fleet.OutcomeUnverified || res.Reason != fleet.ReasonExchangeNotManaged {
			s.t.Errorf("%s reported inference: %+v", d.rid(""), res)
		}
	default:
		res = s.exchange(d, "inference", "inf", d.request)
		if res.Outcome != fleet.OutcomeVerified || !res.Applied {
			s.t.Errorf("%s inference: %+v", d.rid(""), res)
		}
	}
	switch d.behavior {
	case bhPolicyOK:
		cp := s.exchange(d, "content_policy", "cp", d.policyRequest)
		if cp.Outcome != fleet.OutcomeEnforced {
			s.t.Errorf("%s content policy: %+v", d.rid(""), cp)
		}
	case bhPolicyNot:
		cp := s.exchange(d, "content_policy", "cp", d.request)
		if cp.Outcome != fleet.OutcomeNotEnforced || cp.Reason != fleet.ReasonPolicyNotEnforced {
			s.t.Errorf("%s content policy: %+v", d.rid(""), cp)
		}
	}
}

// newSim builds the two-tenant fixture, a router with per-request identities
// that is safe for concurrent use, and the fleets' rings, rollouts and devices.
func newSim(t *testing.T) *sim {
	t.Helper()
	f := newAPFixture(t)

	// Tenant B gets copies of tenant A's seeded model and access point records.
	for _, kind := range []string{"model-surface", "tool-connection", clientplex.Kind, AccessPointKind} {
		recs, err := f.store.List(context.Background(), "tenant", kind)
		if err != nil || len(recs) == 0 {
			t.Fatalf("seed %s: %v (%d records)", kind, err, len(recs))
		}
		for _, rec := range recs {
			if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "other", Kind: kind, ID: rec.ID, Spec: rec.Spec}, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	origin := f.upstream.URL
	runtime, err := connections.New(connections.Config{Network: endpointpolicy.Config{AllowedOrigins: []string{origin}, AllowLoopback: true}, Identities: []connections.Identity{
		{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{origin}},
		{ID: "host", TenantID: "other", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{origin}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &sim{t: t, callers: map[string]fleetCaller{}, exp: map[*simDev]simExp{}, store: f.store,
		refusals: map[string]int{}, claims: map[string]int{}, counters: map[string]int{}}
	h := NewConnectedHandler(f.store, runtime, func(r *http.Request) (string, error) {
		tn, _ := r.Context().Value(fleetTenantKey{}).(string)
		return tn, nil
	}, nil, true)
	h.PublicURL = "https://gateway.example"
	h.AccessPoint.AuthorizationServers = []string{"https://auth.example"}
	s.ledger = usageledger.NewMemoryStore()
	h.Ledger = usageledger.NewRecorder(s.ledger, usageledger.WithErrorHandler(func(_ usageledger.Record, err error) { t.Errorf("ledger write failed: %v", err) }))
	h.fleetClock = s.clock
	h.Store = &fleetHookStore{Store: f.store,
		beforePut: func(rec resources.Record, expected uint64) error {
			if hook := s.putHook.Load(); hook != nil {
				return (*hook)(rec, expected)
			}
			return nil
		},
		deleteErr: func(tenant, kind, id string) error {
			if hook := s.delHook.Load(); hook != nil {
				return (*hook)(tenant, kind, id)
			}
			return nil
		}}
	s.h = h

	add := func(name, tenant string, c fleetCaller) {
		c.tenant = tenant
		s.callers[name] = c
	}
	add("a-admin", "tenant", fleetUser("admin-a", models.RoleAdmin))
	add("b-admin", "other", fleetUser("admin-b", models.RoleAdmin))

	router := chi.NewRouter()
	// The API's own request ID middleware: a unique ID per request, returned in
	// X-Aiplex-Request-Id on access point routes.
	router.Use(requestIDMiddleware("sim"))
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			c, ok := s.callers[strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")]
			if !ok {
				http.Error(w, "unknown caller", http.StatusUnauthorized)
				return
			}
			ctx := context.WithValue(req.Context(), fleetTenantKey{}, c.tenant)
			ctx = context.WithValue(ctx, keyWIFIdentity, c.identity)
			ctx = context.WithValue(ctx, keyWIFAccess, c.access)
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) { h.MountFleet(r) })
	s.srv = httptest.NewServer(router)
	t.Cleanup(s.srv.Close)

	for _, spec := range []struct {
		tenant string
		count  int
		assign func(int) (string, string)
		base   int
	}{{"A", 70, simAssignA, 1000}, {"B", 30, simAssignB, 2000}} {
		tn := "tenant"
		if spec.tenant == "B" {
			tn = "other"
		}
		for i := 0; i < spec.count; i++ {
			ring, beh := spec.assign(i)
			d := &simDev{tenant: spec.tenant, idx: i, ring: ring, behavior: beh, principal: fleetDevicePrincipal(tn, spec.base+i), binding: fleetBindingID(spec.base + i)}
			d.deviceWho = fmt.Sprintf("%s-device-%03d", strings.ToLower(spec.tenant), i)
			d.devWho = fmt.Sprintf("%s-dev-%03d", strings.ToLower(spec.tenant), i)
			dev := apUser(fmt.Sprintf("sim-%s-%03d", strings.ToLower(spec.tenant), i), "platform-eng")
			d.devPrincipal = dev.PrincipalID
			seedFleetBinding(t, f.store, tn, spec.base+i, nil)
			s.callers[d.deviceWho] = fleetBoundDevice(tn, spec.base+i)
			c := fleetCaller{identity: dev, access: &models.ResolvedAccess{Identity: *dev, Scopes: apAllScopes, Roles: []models.IAMRole{models.RoleViewer}}}
			s.callers[d.devWho] = c
			for _, name := range []string{d.deviceWho, d.devWho} {
				c := s.callers[name]
				c.tenant = tn
				s.callers[name] = c
			}
			s.devs = append(s.devs, d)
		}
	}
	s.addConditionCallers(f.store)
	return s
}

func simRollout(id, digest, previous string, rings ...string) map[string]any {
	return map[string]any{
		"id": id, "access_point": "ide",
		"bundles":           []map[string]any{{"os": "linux", "digest": digest, "previous_digest": previous}},
		"rings":             rings,
		"required_evidence": []string{"files", "sign_in", "inference"},
		"freshness":         map[string]any{"stale_after_seconds": 86400, "offline_after_seconds": 259200},
	}
}

func (s *sim) rolloutRevision(who, id string) string {
	s.t.Helper()
	r := s.fleetCall("rollout "+id, who, "GET", "/rollouts/"+id, nil, "", 200, "")
	var rec struct {
		Revision uint64 `json:"revision"`
	}
	_ = json.Unmarshal(r.body, &rec)
	return fmt.Sprint(rec.Revision)
}

func (s *sim) decide(who, id, action, reason string, override bool, status int, code string) fleetResp {
	s.t.Helper()
	body := map[string]any{"action": action, "reason": reason}
	if override {
		body["override_gate"] = true
	}
	return s.fleetCall(action, who, "POST", "/rollouts/"+id+"/decisions", body, s.rolloutRevision(who, id), status, code)
}

func (s *sim) gateOf(r fleetResp) fleet.GateResult {
	s.t.Helper()
	var g fleet.GateResult
	raw, _ := json.Marshal(r.details()["gate"])
	if err := json.Unmarshal(raw, &g); err != nil || len(g.Rings) == 0 || g.Met {
		s.t.Errorf("gate details: %s", r.body)
	}
	return g
}

func TestFleetSimulationHundredDevices(t *testing.T) {
	s := newSim(t)
	phase := func(name string, fn func(t *testing.T)) {
		t.Helper()
		defer func(old *testing.T) { s.t = old }(s.t)
		if !t.Run(name, func(t *testing.T) { s.t = t; fn(t) }) {
			t.FailNow()
		}
	}
	// Time moves by the offset only: receipts are stamped with the real clock
	// plus it, so ledger records made by real model calls stay ordered with
	// the receipts around them. The offset starts 80 hours back so that
	// devices which report once are offline by the time the others report.
	s.offset.Store(int64(-80 * time.Hour))

	var tenantA, tenantB []*simDev
	phase("enroll", func(t *testing.T) {
		// Tenant A's create is interrupted after its first claim and resumed;
		// tenant B's fails at activation and is retried by two racing callers.
		s.seedRings("a-admin", []string{"canary", "early", "broad"}, [][3]int{{100, 1, 0}, {90, 1, 1}, {80, 1, 2}})
		s.createAInterrupted()
		s.seedRings("b-admin", []string{"all"}, [][3]int{{100, 1, 0}})
		s.createBActivationFails()
		s.each(s.devs, func(d *simDev) {
			who := "a-admin"
			if d.tenant == "B" {
				who = "b-admin"
			}
			r := s.fleetCall(d.rid("enroll"), who, "POST", "/devices", map[string]any{"agent": fleetAgent, "binding": d.binding, "ring": d.ring, "os": "linux"}, "", 201, "")
			var rec struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(r.body, &rec)
			d.id = rec.ID
			if d.id != fleet.DeviceID(s.tenantID(d), d.principal) {
				t.Errorf("%s device ID %s", d.rid(""), d.id)
			}
		})
		tenantA, tenantB = s.of("A", ""), s.of("B", "")
		if len(tenantA) != 70 || len(tenantB) != 30 {
			t.Fatalf("devices %d %d", len(tenantA), len(tenantB))
		}
		for _, d := range s.devs {
			s.exp[d] = simExp{fleet.StateUnknown, false}
		}
		s.checkCounts("enrolled", "A")
		s.checkCounts("enrolled", "B")
	})

	phase("reports", func(t *testing.T) {
		// Devices that report once do so while the clock is far behind.
		var late, stale []*simDev
		for _, d := range s.devs {
			if d.is(bhOffline) {
				late = append(late, d)
			}
			if d.is(bhStale) {
				stale = append(stale, d)
			}
		}
		s.each(late, s.deviceFiles)
		s.offset.Store(int64(-30 * time.Hour))
		s.each(stale, s.deviceFiles)
		s.offset.Store(0)

		var active []*simDev
		for _, d := range s.devs {
			if !d.is(bhOffline, bhStale, bhNever) {
				active = append(active, d)
			}
		}
		s.each(active, s.deviceFiles)
		s.each(active, s.signIn)
		var calling []*simDev
		for _, d := range active {
			switch {
			case d.managed():
				calling = append(calling, d)
			case d.is(bhMCP):
				d.request = fmt.Sprintf("sim-mcp-%s-%03d", d.tenant, d.idx)
				s.seedRecord(s.tenantID(d), d.request, d.devPrincipal, usageledger.PlaneMCP, usageledger.SourceManaged, usageledger.StatusOK, nil)
			case d.is(bhReported):
				d.request = fmt.Sprintf("sim-reported-%s-%03d", d.tenant, d.idx)
				s.seedRecord(s.tenantID(d), d.request, d.devPrincipal, usageledger.PlaneLLM, usageledger.SourceReported, usageledger.StatusOK, nil)
			}
			if d.is(bhPolicyOK) {
				// Tenant A's rollout is generic: any managed hook's deny
				// counts, including a size limit (device 46).
				d.policyRequest = fmt.Sprintf("sim-deny-%s-%03d", d.tenant, d.idx)
				summary := fleetDenySummary("p/h", "http", "request", 1, "blocked")
				if d.idx == 46 {
					summary = fleetDenySummary("p/size", "size_limit", "request", 1, "max_chars")
				}
				s.seedRecord(s.tenantID(d), d.policyRequest, d.devPrincipal, usageledger.PlaneLLM, usageledger.SourceManaged, usageledger.StatusDenied, summary)
			}
		}
		s.each(calling, func(d *simDev) { d.request = s.modelCall(d) })
		s.h.Ledger.Flush()
		s.each(active, func(d *simDev) {
			if d.is(bhPreconf, bhChanged, bhShadow) {
				return
			}
			s.inference(d)
		})

		for _, d := range s.devs {
			s.exp[d] = phase1(d.behavior)
		}
		repA := s.checkCounts("first reports", "A")
		s.checkCounts("first reports", "B")
		if len(repA.Devices) != 70 {
			t.Errorf("tenant A status lists %d devices", len(repA.Devices))
		}

		// An out-of-order plan receipt left the verify in place.
		reports := s.deviceReports(repA)
		s.checkGenericClaims(reports)
		for _, d := range tenantA {
			if !d.is(bhOrder) {
				continue
			}
			for _, e := range reports[d.id].Evidence {
				if e.Kind == fleet.EvidenceFiles && (e.State != fleet.StateReported || e.Digest != s.phase1Digest(d)) {
					t.Errorf("%s files evidence after an older plan: %+v", d.rid(""), e)
				}
			}
		}
		// A late laptop is offline because of its last receipt, not for lack of one.
		for _, d := range tenantA {
			switch {
			case d.is(bhOffline) && reports[d.id].State != fleet.StateOffline,
				d.is(bhNever) && (reports[d.id].State != fleet.StateUnknown || reports[d.id].Reason != fleet.ReasonNoDeviceReceipt),
				d.is(bhChanged) && reports[d.id].State != fleet.StateConflict:
				t.Errorf("%s report: %+v", d.rid(""), reports[d.id])
			}
		}
	})

	phase("tenant separation", func(t *testing.T) {
		devA := s.pick("A", 3, 3)[0]
		devB := s.pick("B", 6, 6)[0]
		// B's developer cannot attach a sign-in to A's device, even with A's real code.
		body := s.devBody(devB, "sign_in", devB.rid("cross-signin"), map[string]any{"device_id": devA.id, "presence_code": devA.code,
			"sign_in": map[string]any{"named_context_matches": true, "active_context_matches": true, "url_source": "context"}})
		s.receipt("cross-tenant sign-in", devB.devWho, body, 403, "FLEET_PRESENCE_REJECTED")
		// B's developer cannot verify an exchange that only exists in A.
		res := s.exchange(devB, "inference", "cross-inf", devA.request)
		if res.Outcome != fleet.OutcomeUnverified || res.Reason != fleet.ReasonExchangeNotFound {
			t.Errorf("cross-tenant request ID: %+v", res)
		}
		// A claim AIPlex cannot find never replaces evidence backed by a ledger
		// record, so the device stays verified.
		if res.Applied {
			t.Errorf("an unknown request ID replaced verified evidence: %+v", res)
		}
		s.checkCounts("cross-tenant claim", "B")
		// Re-sending the verified request ID keeps the device verified.
		if again := s.exchange(devB, "inference", "cross-again", devB.request); again.Outcome != fleet.OutcomeVerified {
			t.Errorf("re-sent verified request: %+v", again)
		}
		s.checkCounts("re-sent verified request", "B")

		// B's operators see no A data.
		list := s.fleetCall("B devices", "b-admin", "GET", "/devices", nil, "", 200, "")
		var recs []resources.Record
		if err := json.Unmarshal(list.body, &recs); err != nil || len(recs) != 30 {
			t.Fatalf("tenant B lists %d devices (%v)", len(recs), err)
		}
		for _, rec := range recs {
			if !strings.HasPrefix(rec.ID, "dev-") || s.byID(rec.ID) == nil || s.byID(rec.ID).tenant != "B" {
				t.Errorf("tenant B device list holds %s", rec.ID)
			}
		}
		s.fleetCall("B reads A rollout", "b-admin", "GET", "/rollouts/claude-code-a", nil, "", 404, "NOT_FOUND")
		s.fleetCall("B reads A status", "b-admin", "GET", "/rollouts/claude-code-a/status", nil, "", 404, "NOT_FOUND")
		s.fleetCall("B reads A device", "b-admin", "GET", "/devices/"+devA.id, nil, "", 404, "NOT_FOUND")
		s.fleetCall("A reads B rollout", "a-admin", "GET", "/rollouts/claude-code-b", nil, "", 404, "NOT_FOUND")
		repA, repB := s.status("A"), s.status("B")
		for _, d := range repA.Devices {
			if s.byID(d.DeviceID).tenant != "A" {
				t.Errorf("A status holds %s", d.DeviceID)
			}
		}
		for _, d := range repB.Devices {
			if s.byID(d.DeviceID).tenant != "B" {
				t.Errorf("B status holds %s", d.DeviceID)
			}
		}
		if len(repA.Devices) != 70 || len(repB.Devices) != 30 {
			t.Errorf("status devices: A %d, B %d", len(repA.Devices), len(repB.Devices))
		}
	})

	canary, early := s.of("A", "canary"), s.of("A", "early")
	phase("promote canary", func(t *testing.T) {
		r := s.decide("a-admin", "claude-code-a", "promote", "canary looks done", false, 409, "FLEET_GATE_UNMET")
		g := s.gateOf(r)
		if g.Rings[0].Ring != "canary" || g.Rings[0].Counts.Conflict != 3 || g.Rings[0].Counts.Verified != 7 {
			t.Errorf("gate details: %+v", g.Rings)
		}
		if st := s.status("A"); st.Stage != 0 || st.State != fleet.StateActive {
			t.Errorf("refused promote moved the rollout: %s stage %d", st.State, st.Stage)
		}

		// The conflicting canary laptops converge, and their developers make a new managed call.
		resolved := s.pick("A", 0, 2)
		s.each(resolved, func(d *simDev) {
			res := s.receipt(d.rid("resolve"), d.deviceWho, s.filesBody(d.rid("resolve"), s.clock(), fleet.StageVerify, s.desired(d), fleet.FileCurrent), 200, "")
			if res.Outcome != fleet.OutcomeConverged {
				t.Errorf("%s resolve: %+v", d.rid(""), res)
			}
			d.code = res.PresenceCode
		})
		s.each(resolved, func(d *simDev) { d.request = s.modelCall(d) })
		s.h.Ledger.Flush()
		s.each(resolved, func(d *simDev) {
			if res := s.exchange(d, "inference", "inf2", d.request); res.Outcome != fleet.OutcomeVerified {
				t.Errorf("%s inference: %+v", d.rid(""), res)
			}
		})
		s.set(resolved, fleet.StateVerified, true)
		s.checkCounts("canary resolved", "A")

		r = s.decide("a-admin", "claude-code-a", "promote", "canary verified", false, 200, "")
		var res fleet.DecisionResult
		_ = json.Unmarshal(r.body, &res)
		if res.Rollout.Status.Stage != 1 || res.Decision.GateOverridden {
			t.Errorf("promote: %s", r.body)
		}
		// Early now expects the desired bundle: what it reported is the previous one.
		for _, d := range early {
			switch d.behavior {
			case bhNormal, bhOrder:
				s.exp[d] = simExp{fleet.StatePending, false}
			case bhShadow:
				s.exp[d] = simExp{fleet.StateFailed, false}
			}
		}
		rep := s.checkCounts("early promoted", "A")
		if rep.Stage != 1 {
			t.Errorf("stage %d", rep.Stage)
		}
		for _, d := range early {
			if d.is(bhNormal, bhOrder) {
				dr := s.deviceReports(rep)[d.id]
				if dr.ExpectedDigest != s.desired(d) || dr.State != fleet.StatePending || dr.Reason != fleet.ReasonDigestPending {
					t.Errorf("%s after promote: %+v", d.rid(""), dr)
				}
			}
		}
	})

	var half, rest []*simDev
	phase("early reports, rollback decided mid-rollout", func(t *testing.T) {
		half, rest = s.pick("A", 18, 23), s.pick("A", 24, 29)
		s.each(half, func(d *simDev) {
			res := s.receipt(d.rid("early"), d.deviceWho, s.filesBody(d.rid("early"), s.clock(), fleet.StageVerify, s.desired(d), fleet.FileCurrent), 200, "")
			d.code = res.PresenceCode
		})
		s.each(half, func(d *simDev) { d.request = s.modelCall(d) })
		s.h.Ledger.Flush()
		s.each(half, func(d *simDev) {
			if res := s.exchange(d, "inference", "inf2", d.request); res.Outcome != fleet.OutcomeVerified {
				t.Errorf("%s inference: %+v", d.rid(""), res)
			}
		})
		s.set(half, fleet.StateVerified, true)
		s.checkCounts("half of early reported", "A")

		r := s.decide("a-admin", "claude-code-a", "rollback", "early laptops misbehave", false, 200, "")
		var res fleet.DecisionResult
		_ = json.Unmarshal(r.body, &res)
		if len(res.Notices) != 1 || res.Notices[0] != fleet.RollbackNotice || res.Rollout.Status.State != fleet.StateRollingBack {
			t.Errorf("rollback decision: %s", r.body)
		}
		// Every promoted device now expects the previous bundle.
		s.set(canary, fleet.StatePending, false)
		s.set(half, fleet.StatePending, false)
		s.set(rest, fleet.StateVerified, true) // still on the previous bundle, with inference after convergence
		s.set(s.pick("A", 12, 12), fleet.StateFailed, true)
		rep := s.checkCounts("rolling back", "A")
		if rep.State != fleet.StateRollingBack || len(rep.Notices) != 1 || rep.Notices[0] != fleet.RollbackNotice {
			t.Errorf("status notices: %s %v", rep.State, rep.Notices)
		}
		reports := s.deviceReports(rep)
		for _, d := range append(append([]*simDev{}, canary...), half...) {
			dr := reports[d.id]
			if dr.State != fleet.StatePending || dr.Reason != fleet.ReasonDigestPending || dr.ExpectedDigest != s.previous(d) {
				t.Errorf("%s on the desired digest after rollback: %+v", d.rid(""), dr)
			}
		}
		for _, d := range rest {
			if dr := reports[d.id]; dr.State != fleet.StateVerified {
				t.Errorf("%s on the previous digest: %+v", d.rid(""), dr)
			}
		}
	})

	phase("rollback completes", func(t *testing.T) {
		g := s.gateOf(s.decide("a-admin", "claude-code-a", "complete", "all back", false, 409, "FLEET_GATE_UNMET"))
		if g.Rings[0].Counts.FilesReported != 0 {
			t.Errorf("rollback gate: %+v", g.Rings)
		}
		back := func(devs []*simDev) {
			s.each(devs, func(d *simDev) {
				res := s.receipt(d.rid("back"), d.deviceWho, s.filesBody(d.rid("back"), s.clock(), fleet.StageVerify, s.previous(d), fleet.FileCurrent), 200, "")
				if res.Outcome != fleet.OutcomeConverged {
					t.Errorf("%s back: %+v", d.rid(""), res)
				}
			})
			// Converged on the previous bundle; their inference predates that convergence.
			s.set(devs, fleet.StatePending, true)
		}
		back(canary)
		s.checkCounts("canary back on previous", "A")
		g = s.gateOf(s.decide("a-admin", "claude-code-a", "complete", "canary back", false, 409, "FLEET_GATE_UNMET"))
		if g.Rings[1].Counts.FilesReported != 7 {
			t.Errorf("early before its devices reported: %+v", g.Rings[1])
		}
		back(half)
		rep := s.checkCounts("every reachable device back", "A")
		g = s.gateOf(s.decide("a-admin", "claude-code-a", "complete", "reachable back", false, 409, "FLEET_GATE_UNMET"))
		if g.Rings[0].Counts.FilesReported != 10 || g.Rings[1].Counts.FilesReported != 13 || g.Rings[1].Counts.Devices != 20 {
			t.Errorf("offline devices must still block: %+v", g.Rings)
		}
		reports := s.deviceReports(rep)
		for _, d := range early {
			if d.is(bhOffline) && reports[d.id].State != fleet.StateOffline {
				t.Errorf("%s: %+v", d.rid(""), reports[d.id])
			}
		}

		r := s.decide("a-admin", "claude-code-a", "complete", "offline laptops are being reimaged", true, 200, "")
		var res fleet.DecisionResult
		_ = json.Unmarshal(r.body, &res)
		if res.Rollout.Status.State != fleet.StateRolledBack || !res.Decision.GateOverridden || res.Decision.Gate == nil || res.Decision.Gate.Met {
			t.Errorf("override complete: %s", r.body)
		}
		final := s.checkCounts("rolled back", "A")
		if final.State != fleet.StateRolledBack || len(final.Notices) != 1 || final.Notices[0] != fleet.RollbackNotice {
			t.Errorf("rolled back status: %s %v", final.State, final.Notices)
		}
		got := s.fleetCall("rollout record", "a-admin", "GET", "/rollouts/claude-code-a", nil, "", 200, "")
		var rec struct {
			Spec fleet.Rollout `json:"spec"`
		}
		_ = json.Unmarshal(got.body, &rec)
		var actions []string
		overridden := 0
		for _, d := range rec.Spec.Status.Decisions {
			actions = append(actions, string(d.Action))
			if d.GateOverridden {
				overridden++
			}
		}
		if strings.Join(actions, ",") != "create,activate,promote,rollback,complete" || overridden != 1 {
			t.Errorf("decision history %v (overridden %d)", actions, overridden)
		}
	})

	// The merge conditions, exercised with the same fleet: identity,
	// named rehearsals, enrollment isolation and crash recovery.
	phase("identity", func(t *testing.T) { s.identityChecks() })
	phase("named content-policy rehearsals", func(t *testing.T) { s.rehearsals() })
	phase("enrollment isolation", func(t *testing.T) { s.enrollmentIsolation() })
	phase("crash recovery and ring retirement", func(t *testing.T) { s.crashRecoveryAndRings() })
	phase("tallies", func(t *testing.T) { simAssertTallies(t, s) })

	t.Cleanup(func() {
		simLogTallies(t, s)
		t.Logf("fleet simulation: %d devices (A %d, B %d), clock offsets -80h, -30h and 0", len(s.devs), len(tenantA), len(tenantB))
		t.Logf("receipts sent %d: replays %d, not applied (older observation) %d, refused %d", s.sent.Load(), s.replays.Load(), s.notApplied.Load(), s.rejected.Load())
		t.Logf("%-8s %-7s %7s %8s %7s %8s %6s %6s %7s %7s %13s", "tenant", "ring", "devices", "verified", "pending", "conflict", "failed", "stale", "offline", "unknown", "files_reported")
		for _, tn := range []string{"A", "B"} {
			for _, ring := range s.rings(tn) {
				c := s.expected(tn, ring)
				t.Logf("%-8s %-7s %7d %8d %7d %8d %6d %6d %7d %7d %13d", tn, ring, c.Devices, c.Verified, c.Pending, c.Conflict, c.Failed, c.Stale, c.Offline, c.Unknown, c.FilesReported)
			}
		}
		var behaviors []string
		counts := map[string]int{}
		for _, d := range s.devs {
			counts[d.tenant+" "+d.behavior]++
		}
		for k, v := range counts {
			behaviors = append(behaviors, fmt.Sprintf("%s=%d", k, v))
		}
		sort.Strings(behaviors)
		t.Logf("behaviors: %s", strings.Join(behaviors, " "))
	})
}

func (s *sim) byID(id string) *simDev {
	for _, d := range s.devs {
		if d.id == id {
			return d
		}
	}
	return nil
}

func (s *sim) seedRings(who string, rings []string, gates [][3]int) {
	for i, id := range rings {
		s.fleetCall("ring "+id, who, "PUT", "/rings/"+id, ringBody(id, gates[i][0], gates[i][1], gates[i][2]), "", 200, "")
	}
}
