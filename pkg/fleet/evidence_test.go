package fleet

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const dev = "principal-" + "0000000000000000000000000000000000000000000000000000000000000001"
const devl = "principal-" + "0000000000000000000000000000000000000000000000000000000000000002"

func devCtx(now time.Time) IngestContext {
	return IngestContext{Now: now, PrincipalID: dev, CallerKind: "agent"}
}

func devlCtx(now time.Time, v *ExchangeVerdict) IngestContext {
	return IngestContext{Now: now, PrincipalID: devl, CallerKind: "user", Exchange: v}
}

func mustIngest(t *testing.T, ev Evidence, r Receipt, c IngestContext) (Evidence, ReceiptResult) {
	t.Helper()
	out, res, err := Ingest(ev, r, c)
	if err != nil {
		t.Fatal(err)
	}
	return out, res
}

func TestIngestFilesOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		mod     func(*FilesReport)
		outcome string
		reason  string
	}{
		{"converged", func(f *FilesReport) {}, OutcomeConverged, ""},
		{"conflict", func(f *FilesReport) { f.Decisions[0].Action = FileConflict }, OutcomeConflict, ""},
		{"pending install", func(f *FilesReport) { f.Decisions[0].Action = FileInstall }, OutcomePending, ""},
		{"pending apply stage", func(f *FilesReport) { f.Stage = StageApply }, OutcomePending, ""},
		{"no decisions", func(f *FilesReport) { f.Decisions = nil }, OutcomePending, ""},
		{"failed", func(f *FilesReport) { f.Reason = ReasonCheckFailed }, OutcomeFailed, ReasonCheckFailed},
	}
	for _, c := range cases {
		r := filesReceipt("receipt-1", t0, dg("a"), FileCurrent)
		c.mod(r.Files)
		ev, res := mustIngest(t, Evidence{DeviceID: "dev-x"}, r, devCtx(t0))
		if res.Outcome != c.outcome || res.Reason != c.reason || !res.Applied || res.Replayed || res.DeviceID != "dev-x" {
			t.Errorf("%s: %+v", c.name, res)
		}
		if ev.Files.Verification != ReportedByCaller || ev.Files.Origin != OriginDevice {
			t.Errorf("%s: %+v", c.name, ev.Files.Observation)
		}
		if (c.outcome == OutcomeConverged) != (ev.Files.ConvergedSince != nil) {
			t.Errorf("%s: ConvergedSince %v", c.name, ev.Files.ConvergedSince)
		}
		if ev.LastSeenAt == nil || !ev.LastSeenAt.Equal(t0) {
			t.Errorf("%s: LastSeenAt", c.name)
		}
	}
}

func TestIngestObservedAtClamped(t *testing.T) {
	r := filesReceipt("receipt-1", t0.Add(time.Minute), dg("a"), FileCurrent)
	ev, _ := mustIngest(t, Evidence{}, r, devCtx(t0))
	if !ev.Files.ObservedAt.Equal(t0) || !ev.Files.ReceivedAt.Equal(t0) {
		t.Fatalf("%+v", ev.Files.Observation)
	}
}

func TestIngestReplayAndConflict(t *testing.T) {
	r := filesReceipt("receipt-1", t0, dg("a"), FileCurrent)
	ev, first := mustIngest(t, Evidence{DeviceID: "d"}, r, devCtx(t0))
	later := t0.Add(time.Hour)
	c := devCtx(later)
	c.NewPresenceCode = "fpc_" + strings.Repeat("aa", 16)
	ev2, res := mustIngest(t, ev, r, c)
	if !res.Replayed || res.Applied != first.Applied || res.Outcome != first.Outcome || res.PresenceCode != c.NewPresenceCode {
		t.Fatalf("%+v", res)
	}
	if !reflect.DeepEqual(ev2.Files, ev.Files) || len(ev2.Recent) != 1 {
		t.Fatal("replay must not change observations or Recent")
	}
	if !ev2.LastSeenAt.Equal(later) || len(ev2.Presence) != 1 {
		t.Fatalf("replay must touch device: %+v", ev2)
	}
	other := filesReceipt("receipt-1", t0, dg("b"), FileCurrent)
	if _, _, err := Ingest(ev, other, devCtx(later)); !errors.Is(err, ErrReceiptConflict) {
		t.Fatal(err)
	}
	// Replay of a not-applied receipt repeats Applied=false.
	old := filesReceipt("receipt-0", t0.Add(-time.Hour), dg("a"), FileCurrent)
	ev3, r3 := mustIngest(t, ev, old, devCtx(later))
	if r3.Applied {
		t.Fatal("older receipt applied")
	}
	_, r4 := mustIngest(t, ev3, old, devCtx(later))
	if r4.Applied || !r4.Replayed {
		t.Fatalf("%+v", r4)
	}
	// Developer replay does not touch LastSeenAt.
	same := Receipt{ReceiptID: "receipt-s", Kind: EvidenceSignIn, ObservedAt: t0, SignIn: &SignInReport{true, true, URLSourceContext}}
	evs, _ := mustIngest(t, Evidence{}, same, devlCtx(t0, nil))
	evs2, _ := mustIngest(t, evs, same, devlCtx(later, nil))
	if evs2.LastSeenAt != nil {
		t.Fatal("developer receipts must not set LastSeenAt")
	}
}

func TestIngestOrdering(t *testing.T) {
	newer := filesReceipt("receipt-n", t0, dg("a"), FileCurrent)
	ev, _ := mustIngest(t, Evidence{}, newer, devCtx(t0))
	older := filesReceipt("receipt-o", t0.Add(-time.Minute), dg("b"), FileInstall)
	ev2, res := mustIngest(t, ev, older, devCtx(t0))
	if res.Applied || res.Outcome != OutcomePending || ev2.Files.Digest != dg("a") {
		t.Fatalf("%+v %+v", res, ev2.Files)
	}
	// Equal time: later arrival wins.
	eq := filesReceipt("receipt-e", t0, dg("c"), FileCurrent)
	ev3, res := mustIngest(t, ev, eq, devCtx(t0.Add(time.Second)))
	if !res.Applied || ev3.Files.Digest != dg("c") {
		t.Fatal("equal time must apply")
	}
}

func TestIngestConvergedSince(t *testing.T) {
	var ev Evidence
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ev, _ = mustIngest(t, ev, filesReceipt("receipt-1", at(0), dg("a"), FileCurrent), devCtx(at(0)))
	ev, _ = mustIngest(t, ev, filesReceipt("receipt-2", at(10), dg("a"), FileCurrent), devCtx(at(10)))
	if !ev.Files.ConvergedSince.Equal(at(0)) {
		t.Fatalf("kept: %v", ev.Files.ConvergedSince)
	}
	ev, _ = mustIngest(t, ev, filesReceipt("receipt-3", at(20), dg("b"), FileCurrent), devCtx(at(20)))
	if !ev.Files.ConvergedSince.Equal(at(20)) {
		t.Fatalf("digest change: %v", ev.Files.ConvergedSince)
	}
	ev, _ = mustIngest(t, ev, filesReceipt("receipt-4", at(30), dg("b"), FileInstall), devCtx(at(30)))
	if ev.Files.ConvergedSince != nil {
		t.Fatal("not converged clears")
	}
	ev, _ = mustIngest(t, ev, filesReceipt("receipt-5", at(40), dg("b"), FileCurrent), devCtx(at(40)))
	if !ev.Files.ConvergedSince.Equal(at(40)) {
		t.Fatalf("run broken: %v", ev.Files.ConvergedSince)
	}
}

func TestIngestSignIn(t *testing.T) {
	cases := []struct {
		name        string
		in          SignInReport
		outcome, rs string
	}{
		{"ok", SignInReport{true, true, URLSourceContext}, OutcomeSignedIn, ""},
		{"shadowed", SignInReport{false, true, URLSourceContext}, OutcomeContextMismatch, ReasonContextShadowed},
		{"not active", SignInReport{true, false, URLSourceContext}, OutcomeContextMismatch, ReasonContextNotActive},
		{"url source", SignInReport{true, true, URLSourceEnv}, OutcomeContextMismatch, ReasonContextNotActive},
	}
	for _, c := range cases {
		r := Receipt{ReceiptID: "receipt-s", Kind: EvidenceSignIn, ObservedAt: t0, SignIn: &c.in}
		ev, res := mustIngest(t, Evidence{}, r, devlCtx(t0, nil))
		if res.Outcome != c.outcome || res.Reason != c.rs || ev.SignIn.PrincipalID != devl || ev.SignIn.CallerKind != "user" || ev.SignIn.Verification != VerifiedByAIPlex {
			t.Errorf("%s: %+v", c.name, res)
		}
	}
}

func TestIngestExchangeAndDeveloperChange(t *testing.T) {
	signin := Receipt{ReceiptID: "receipt-s", Kind: EvidenceSignIn, ObservedAt: t0, SignIn: &SignInReport{true, true, URLSourceContext}}
	infr := Receipt{ReceiptID: "receipt-i", Kind: EvidenceInference, ObservedAt: t0.Add(time.Minute), Inference: &ExchangeReport{RequestID: "req", Harness: HarnessCodex}}
	if _, _, err := Ingest(Evidence{}, infr, devlCtx(t0, &ExchangeVerdict{})); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("no sign-in: %v", err)
	}
	ev, _ := mustIngest(t, Evidence{}, signin, devlCtx(t0, nil))
	// Someone else signed in.
	c := devlCtx(t0, &ExchangeVerdict{})
	c.PrincipalID = "principal-other"
	if _, _, err := Ingest(ev, infr, c); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("other principal: %v", err)
	}
	if _, _, err := Ingest(ev, infr, devlCtx(t0, nil)); err == nil || errors.Is(err, ErrSignInRequired) {
		t.Fatalf("nil verdict must be an error: %v", err)
	}
	ro := testRollout()
	v := &ExchangeVerdict{Outcome: OutcomeVerified, RecordID: "rec1", StartedAt: t0.Add(30 * time.Second)}
	c = devlCtx(t0.Add(time.Hour), v)
	c.Rollout = &ro
	ev, res := mustIngest(t, ev, infr, c)
	x := ev.Inference
	if res.Outcome != OutcomeVerified || !x.ObservedAt.Equal(v.StartedAt) || x.AccessPoint != "eng" || x.RecordID != "rec1" || x.PrincipalID != devl || x.RolloutID != "r1" || x.Harness != HarnessCodex {
		t.Fatalf("%+v %+v", res, x)
	}
	// Content policy uses its own slot.
	cp := Receipt{ReceiptID: "receipt-c", Kind: EvidenceContentPolicy, ObservedAt: t0, ContentPolicy: &ExchangeReport{RequestID: "req2"}}
	ev, _ = mustIngest(t, ev, cp, devlCtx(t0, &ExchangeVerdict{Outcome: OutcomeEnforced}))
	if ev.ContentPolicy == nil || ev.Inference == nil {
		t.Fatal("slots")
	}
	// A new developer signing in clears both.
	s2 := Receipt{ReceiptID: "receipt-s2", Kind: EvidenceSignIn, ObservedAt: t0.Add(2 * time.Hour), SignIn: &SignInReport{true, true, URLSourceContext}}
	c = devlCtx(t0.Add(2*time.Hour), nil)
	c.PrincipalID = "principal-new"
	ev, _ = mustIngest(t, ev, s2, c)
	if ev.Inference != nil || ev.ContentPolicy != nil || ev.SignIn.PrincipalID != "principal-new" {
		t.Fatalf("%+v", ev)
	}
	// An older sign-in from another developer is not applied and clears nothing.
	ev, _ = mustIngest(t, ev, Receipt{ReceiptID: "receipt-s3", Kind: EvidenceSignIn, ObservedAt: t0, SignIn: &SignInReport{true, true, URLSourceContext}}, devlCtx(t0.Add(3*time.Hour), nil))
	if ev.SignIn.PrincipalID != "principal-new" {
		t.Fatal("older sign-in applied")
	}
}

func TestIngestExchangeFallbackAccessPoint(t *testing.T) {
	ev := Evidence{SignIn: &SignInEvidence{PrincipalID: devl}}
	ro := testRollout()
	c := devlCtx(t0, &ExchangeVerdict{Outcome: OutcomeUnverified, Reason: ReasonExchangeNotFound})
	c.Rollout = &ro
	r := Receipt{ReceiptID: "receipt-i", Kind: EvidenceInference, ObservedAt: t0, Inference: &ExchangeReport{RequestID: "req"}}
	out, res := mustIngest(t, ev, r, c)
	if out.Inference.AccessPoint != "eng" || res.Reason != ReasonExchangeNotFound || !out.Inference.ObservedAt.Equal(t0) {
		t.Fatalf("%+v", out.Inference)
	}
}

func TestIngestPresenceRotation(t *testing.T) {
	var ev Evidence
	codes := []string{"fpc_" + strings.Repeat("01", 16), "fpc_" + strings.Repeat("02", 16), "fpc_" + strings.Repeat("03", 16)}
	for i, code := range codes {
		now := t0.Add(time.Duration(i) * time.Hour)
		c := devCtx(now)
		c.NewPresenceCode = code
		var res ReceiptResult
		ev, res = mustIngest(t, ev, filesReceipt("receipt-"+string(rune('a'+i))+"xxx", now, dg("a"), FileCurrent), c)
		if res.PresenceCode != code || res.PresenceExpiresAt == nil || !res.PresenceExpiresAt.Equal(now.Add(PresenceTTL)) {
			t.Fatalf("%+v", res)
		}
	}
	if len(ev.Presence) != 2 || !ev.PresenceValid(codes[2], t0.Add(2*time.Hour)) || !ev.PresenceValid(codes[1], t0.Add(2*time.Hour)) || ev.PresenceValid(codes[0], t0.Add(2*time.Hour)) {
		t.Fatalf("%+v", ev.Presence)
	}
	// Expired previous code is dropped on rotation.
	later := t0.Add(2*time.Hour + PresenceTTL)
	c := devCtx(later)
	c.NewPresenceCode = "fpc_" + strings.Repeat("04", 16)
	ev, _ = mustIngest(t, ev, filesReceipt("receipt-zzzz", later, dg("a"), FileCurrent), c)
	if len(ev.Presence) != 1 {
		t.Fatalf("%+v", ev.Presence)
	}
	// Developer receipts never rotate.
	c = devlCtx(later, nil)
	c.NewPresenceCode = codes[0]
	ev2, res := mustIngest(t, ev, Receipt{ReceiptID: "receipt-s", Kind: EvidenceSignIn, ObservedAt: later, SignIn: &SignInReport{true, true, URLSourceContext}}, c)
	if res.PresenceCode != "" || len(ev2.Presence) != 1 {
		t.Fatal("developer rotation")
	}
}

func TestIngestRecentCapped(t *testing.T) {
	var ev Evidence
	for i := 0; i < MaxRecentReceipts+10; i++ {
		id := "receipt-" + strings.Repeat("x", 3) + string(rune('A'+i/26)) + string(rune('a'+i%26))
		ev, _ = mustIngest(t, ev, filesReceipt(id, t0.Add(time.Duration(i)*time.Second), dg("a"), FileCurrent), devCtx(t0.Add(time.Hour)))
	}
	if len(ev.Recent) != MaxRecentReceipts {
		t.Fatalf("%d", len(ev.Recent))
	}
	// The oldest was forgotten: its replay is treated as new.
	first := filesReceipt("receipt-xxxAa", t0, dg("a"), FileCurrent)
	if _, res := mustIngest(t, ev, first, devCtx(t0.Add(time.Hour))); res.Replayed {
		t.Fatal("forgotten receipt replayed")
	}
}

func TestIngestNetworkMerge(t *testing.T) {
	net := func(id, p, out, reason string, at time.Time) Receipt {
		return Receipt{ReceiptID: id, Kind: EvidenceNetwork, ObservedAt: at, Network: &NetworkReport{Provider: p, Outcome: out, Reason: reason}}
	}
	var ev Evidence
	var res ReceiptResult
	ev, _ = mustIngest(t, ev, net("receipt-1", ProviderOpenAI, NetworkBlocked, "", t0), devCtx(t0))
	ev, _ = mustIngest(t, ev, net("receipt-2", ProviderAnthropic, NetworkBlocked, "", t0), devCtx(t0))
	ev, res = mustIngest(t, ev, net("receipt-3", ProviderOpenAI, NetworkReachable, "", t0.Add(time.Minute)), devCtx(t0.Add(time.Minute)))
	if res.Outcome != NetworkReachable || res.Reason != ReasonDirectEgressOpen {
		t.Fatalf("%+v", res)
	}
	ev, res = mustIngest(t, ev, net("receipt-4", ProviderGoogle, NetworkFailed, ReasonProbeFailed, t0), devCtx(t0))
	if res.Reason != ReasonProbeFailed {
		t.Fatalf("%+v", res)
	}
	if len(ev.Network) != 3 || ev.Network[0].Provider != ProviderAnthropic || ev.Network[1].Provider != ProviderGoogle || ev.Network[2].Provider != ProviderOpenAI {
		t.Fatalf("%+v", ev.Network)
	}
	if ev.Network[2].Outcome != NetworkReachable {
		t.Fatal("newer wins")
	}
	// Older openai report is not applied; another provider is unaffected.
	ev, res = mustIngest(t, ev, net("receipt-5", ProviderOpenAI, NetworkBlocked, "", t0), devCtx(t0.Add(time.Hour)))
	if res.Applied || res.Outcome != NetworkBlocked || res.Reason != "" || ev.Network[2].Outcome != NetworkReachable {
		t.Fatalf("%+v", res)
	}
}

func TestIngestDoesNotMutateInput(t *testing.T) {
	ro := testRollout()
	ev := Evidence{
		DeviceID: "d", LastSeenAt: &t0,
		Files:     &FilesEvidence{Observation: Observation{Outcome: OutcomeConverged, ObservedAt: t0.Add(-time.Hour)}, Digest: dg("a"), Decisions: []FileDecision{{Path: "/p", Action: FileCurrent}}, ConvergedSince: &t0},
		SignIn:    &SignInEvidence{PrincipalID: devl},
		Inference: &ExchangeEvidence{PrincipalID: devl},
		Network:   []NetworkEvidence{{Provider: ProviderOpenAI, Observation: Observation{Outcome: NetworkBlocked, ObservedAt: t0.Add(-time.Hour)}}},
		Presence:  []PresenceHash{{SHA256: "x", ExpiresAt: t0.Add(time.Hour)}},
		Recent:    []ReceiptKey{{Key: "k"}},
	}
	snap := cloneEvidence(ev)
	c := devCtx(t0.Add(time.Minute))
	c.NewPresenceCode = "fpc_" + strings.Repeat("0a", 16)
	c.Rollout = &ro
	Ingest(ev, filesReceipt("receipt-1", t0, dg("a"), FileCurrent), c)
	Ingest(ev, Receipt{ReceiptID: "receipt-2", Kind: EvidenceNetwork, ObservedAt: t0, Network: &NetworkReport{Provider: ProviderOpenAI, Outcome: NetworkBlocked}}, c)
	Ingest(ev, Receipt{ReceiptID: "receipt-3", Kind: EvidenceSignIn, ObservedAt: t0, SignIn: &SignInReport{true, true, URLSourceContext}}, IngestContext{Now: t0.Add(time.Minute), PrincipalID: "principal-new"})
	if !reflect.DeepEqual(ev, snap) {
		t.Fatal("input mutated")
	}
	pub := ev.Public()
	if pub.Presence != nil || pub.Recent != nil || pub.Files == nil || len(ev.Presence) != 1 || len(ev.Recent) != 1 {
		t.Fatal("Public")
	}
}

func TestIngestNotFoundDoesNotBlockLaterFound(t *testing.T) {
	ev := Evidence{SignIn: &SignInEvidence{PrincipalID: devl}}
	mk := func(id string) Receipt {
		return Receipt{ReceiptID: id, Kind: EvidenceInference, ObservedAt: t0.Add(time.Minute), Inference: &ExchangeReport{RequestID: "req"}}
	}
	nf := &ExchangeVerdict{Outcome: OutcomeUnverified, Reason: ReasonExchangeNotFound}
	ev, res := mustIngest(t, ev, mk("receipt-1"), devlCtx(t0.Add(time.Minute), nf))
	if !res.Applied || ev.Inference.Reason != ReasonExchangeNotFound {
		t.Fatalf("%+v", res)
	}
	// The delayed ledger write lands; its start is before the report time.
	found := &ExchangeVerdict{Outcome: OutcomeVerified, RecordID: "rec1", StartedAt: t0}
	ev, res = mustIngest(t, ev, mk("receipt-2"), devlCtx(t0.Add(2*time.Minute), found))
	if !res.Applied || ev.Inference.Outcome != OutcomeVerified || ev.Inference.RecordID != "rec1" {
		t.Fatalf("%+v %+v", res, ev.Inference)
	}
}

func TestIngestNotFoundDoesNotDowngradeVerified(t *testing.T) {
	ev := Evidence{SignIn: &SignInEvidence{PrincipalID: devl}}
	found := &ExchangeVerdict{Outcome: OutcomeVerified, RecordID: "rec1", StartedAt: t0}
	r1 := Receipt{ReceiptID: "receipt-1", Kind: EvidenceInference, ObservedAt: t0, Inference: &ExchangeReport{RequestID: "req"}}
	ev, _ = mustIngest(t, ev, r1, devlCtx(t0.Add(time.Minute), found))
	nf := &ExchangeVerdict{Outcome: OutcomeUnverified, Reason: ReasonExchangeNotFound}
	r2 := Receipt{ReceiptID: "receipt-2", Kind: EvidenceInference, ObservedAt: t0.Add(time.Hour), Inference: &ExchangeReport{RequestID: "typo"}}
	ev, res := mustIngest(t, ev, r2, devlCtx(t0.Add(time.Hour), nf))
	if res.Applied || res.Reason != ReasonExchangeNotFound || ev.Inference.Outcome != OutcomeVerified {
		t.Fatalf("%+v %+v", res, ev.Inference)
	}
	// A newer found failure still replaces an older verified one.
	wrong := &ExchangeVerdict{Outcome: OutcomeUnverified, Reason: ReasonWrongAccessPoint, RecordID: "rec2", StartedAt: t0.Add(30 * time.Minute)}
	r3 := Receipt{ReceiptID: "receipt-3", Kind: EvidenceInference, ObservedAt: t0.Add(30 * time.Minute), Inference: &ExchangeReport{RequestID: "other"}}
	ev, res = mustIngest(t, ev, r3, devlCtx(t0.Add(time.Hour), wrong))
	if !res.Applied || ev.Inference.Reason != ReasonWrongAccessPoint {
		t.Fatalf("%+v %+v", res, ev.Inference)
	}
}

// A content-policy receipt stores the rule it was judged against, copied so
// a later change to the rollout value cannot alter stored evidence; an
// inference receipt and a generic rollout store none.
func TestIngestContentPolicyKeepsTheJudgedRule(t *testing.T) {
	ev := Evidence{SignIn: &SignInEvidence{PrincipalID: devl}}
	ro := testRollout()
	ro.ContentPolicy = &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "request", Rule: "sdp_match"}
	c := devlCtx(t0, &ExchangeVerdict{Outcome: OutcomeEnforced, Claim: ClaimRuleMatched, Hook: "dlp/armor"})
	c.Rollout = &ro
	cp := Receipt{ReceiptID: "receipt-c", Kind: EvidenceContentPolicy, ObservedAt: t0, ContentPolicy: &ExchangeReport{RequestID: "req"}}
	out, res := mustIngest(t, ev, cp, c)
	if res.Claim != ClaimRuleMatched || res.Hook != "dlp/armor" {
		t.Fatalf("result %+v", res)
	}
	got := out.ContentPolicy.ContentPolicy
	if got == nil || *got != *ro.ContentPolicy || got == ro.ContentPolicy {
		t.Fatalf("stored rule %+v", got)
	}
	ro.ContentPolicy.PolicyRevision = 8
	if got.PolicyRevision != 7 {
		t.Fatal("the stored rule follows the rollout value")
	}
	if cl := cloneEvidence(out); cl.ContentPolicy.ContentPolicy == got {
		t.Fatal("clone shares the stored rule")
	}
	infr := Receipt{ReceiptID: "receipt-i", Kind: EvidenceInference, ObservedAt: t0, Inference: &ExchangeReport{RequestID: "req"}}
	c.Exchange = &ExchangeVerdict{Outcome: OutcomeVerified}
	if out, _ = mustIngest(t, out, infr, c); out.Inference.ContentPolicy != nil {
		t.Fatalf("inference stored a rule: %+v", out.Inference)
	}
	generic := testRollout()
	c.Rollout, c.Exchange = &generic, &ExchangeVerdict{Outcome: OutcomeEnforced, Claim: ClaimHookDenied, Hook: "size/limit"}
	cp.ReceiptID, cp.ObservedAt = "receipt-c2", t0.Add(time.Minute)
	c.Now = t0.Add(time.Minute)
	if out, _ = mustIngest(t, out, cp, c); out.ContentPolicy.ContentPolicy != nil || out.ContentPolicy.Claim != ClaimHookDenied {
		t.Fatalf("generic stored %+v", out.ContentPolicy)
	}
}
