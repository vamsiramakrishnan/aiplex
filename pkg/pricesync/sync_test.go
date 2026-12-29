package pricesync

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestValidateEntriesRefusesWhatTheAPIMustNotStore(t *testing.T) {
	ok := Mapping{Version: 1, Entries: []Entry{
		{SKUID: "AAAA-0001", Model: "model-a", Provider: "google", Meter: usageledger.MeterInput, Status: StatusAccepted},
		{SKUID: "AAAA-0002", Status: StatusIgnored, Note: "storage"},
		{SKUID: "AAAA-0003", Model: "model-a", Provider: "google", Meter: usageledger.MeterOutput, Status: StatusRejected},
	}}
	if err := ok.ValidateEntries(); err != nil {
		t.Fatal(err)
	}
	for name, e := range map[string]Entry{
		"accepted without provider": {SKUID: "BBBB-0001", Model: "model-a", Meter: usageledger.MeterInput, Status: StatusAccepted},
		"bad model":                 {SKUID: "BBBB-0001", Model: "a b", Status: StatusProposed},
		"bad provider":              {SKUID: "BBBB-0001", Provider: "someone", Status: StatusProposed},
		"bad meter":                 {SKUID: "BBBB-0001", Meter: "requests", Status: StatusProposed},
		"control characters":        {SKUID: "BBBB-0001", Note: "a\x00b", Status: StatusIgnored},
		"long note":                 {SKUID: "BBBB-0001", Note: strings.Repeat("n", 401), Status: StatusIgnored},
		"duplicate":                 {SKUID: "AAAA-0001", Status: StatusIgnored},
	} {
		m := Mapping{Version: 1, Entries: append(append([]Entry{}, ok.Entries...), e)}
		if err := m.ValidateEntries(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A mapping file is read with the looser checks: Build reports these.
	if _, err := ParseMapping([]byte("version: 1\nentries:\n  - sku_id: AAAA-0001\n    status: rejected\n  - sku_id: AAAA-0001\n    status: ignored\n")); err != nil {
		t.Fatalf("file with a rejected and a duplicate entry: %v", err)
	}
}

func TestDigestIgnoresEntryOrder(t *testing.T) {
	a := Mapping{Version: 1, Entries: []Entry{{SKUID: "B", Status: StatusIgnored}, {SKUID: "A", Status: StatusIgnored}}}
	b := Mapping{Version: 1, Entries: []Entry{{SKUID: "A", Status: StatusIgnored}, {SKUID: "B", Status: StatusIgnored}}}
	da, err := a.Digest()
	if err != nil {
		t.Fatal(err)
	}
	db, _ := b.Digest()
	b.Entries[0].Status = StatusRejected
	dc, _ := b.Digest()
	if da != db || da == dc || !strings.HasPrefix(da, "sha256:") || len(da) != len("sha256:")+64 {
		t.Fatalf("digests %s %s %s", da, db, dc)
	}
	if a.Entries[0].SKUID != "B" {
		t.Fatal("Canonical changed its receiver")
	}
}

func TestRejectedEntriesAreNeverPriced(t *testing.T) {
	_, plan := fetch(t, Mapping{Version: 1, Entries: []Entry{{SKUID: "AAAA-0001", Model: "model-a", Provider: "google", Meter: usageledger.MeterInput, Status: StatusRejected}}})
	found := false
	for _, u := range plan.Unpriced {
		if u.SKU == "AAAA-0001" && u.Status == "rejected" {
			found = true
		}
	}
	if !found {
		t.Fatalf("rejected entry: %+v", plan.Unpriced)
	}
}

func TestClassify(t *testing.T) {
	synced := usageledger.Price{ID: "gcp-google-model-a", ModelID: "model-a", Provider: "google", Currency: "USD", Scale: 6,
		Meters: map[string]usageledger.Rational{usageledger.MeterInput: {Numerator: 1, Denominator: 1}}, Source: &usageledger.PriceSource{Catalog: SourceCatalog}}
	changed := synced
	changed.Meters = map[string]usageledger.Rational{usageledger.MeterInput: {Numerator: 2, Denominator: 1}}
	manual := changed
	manual.Source = nil
	other := synced
	other.ID = "hand-written"
	for name, tc := range map[string]struct {
		existing []Existing
		replace  bool
		class    string
		rev      uint64
	}{
		"new":                {nil, false, ClassNew, 0},
		"unchanged":          {[]Existing{{ID: synced.ID, Revision: 3, Price: synced}}, false, ClassUnchanged, 3},
		"synced before":      {[]Existing{{ID: synced.ID, Revision: 3, Price: changed}}, false, ClassReplace, 3},
		"manual kept":        {[]Existing{{ID: synced.ID, Revision: 3, Price: manual}}, false, ClassExists, 3},
		"manual replaced":    {[]Existing{{ID: synced.ID, Revision: 3, Price: manual}}, true, ClassReplace, 3},
		"undecodable kept":   {[]Existing{{ID: synced.ID, Revision: 5}}, false, ClassExists, 5},
		"other covers model": {[]Existing{{ID: other.ID, Revision: 7, Price: other}}, true, ClassConflict, 7},
	} {
		class, rev, _ := Classify(synced, tc.existing, tc.replace)
		if class != tc.class || rev != tc.rev {
			t.Errorf("%s: %s %d, want %s %d", name, class, rev, tc.class, tc.rev)
		}
	}
}

func TestDraftMissingReturnsDraftsWithoutChangingTheMapping(t *testing.T) {
	var sent []string
	srv := fakeAccessPoint(t, `{"mappings":[{"sku_id":"AAAA-0003","model":"model-a","provider":"google","meter":"cache_read_tokens","confidence":0.8,"reason":"cached input"}]}`, &sent)
	m := Mapping{Version: 1, Entries: []Entry{{SKUID: "AAAA-0001", Status: StatusIgnored}, {SKUID: "AAAA-0002", Status: StatusIgnored}}}
	snap := Snapshot{SKUs: []SKU{{ID: "AAAA-0001"}, {ID: "AAAA-0002"}, {ID: "AAAA-0003", Description: "Cached Input Text Tokens"}}}
	d := Drafter{HTTP: srv.Client(), BaseURL: srv.URL, Token: "aiplex-test-token", AccessPoint: "team", Model: "model-x"}
	added, notes := DraftMissing(context.Background(), d, m, snap)
	if len(added) != 1 || added[0].SKUID != "AAAA-0003" || added[0].Status != StatusProposed || added[0].SKUDescription != "Cached Input Text Tokens" || len(m.Entries) != 2 {
		t.Fatalf("drafts %+v, mapping %+v", added, m)
	}
	if len(sent) != 1 || strings.Contains(sent[0], "AAAA-0001") || !strings.Contains(notes[0], "1 proposed") {
		t.Fatalf("sent %v notes %v", sent, notes)
	}
	m.Entries = append(m.Entries, added...)
	if added, notes := DraftMissing(context.Background(), d, m, snap); added != nil || !strings.Contains(notes[0], "nothing to draft") {
		t.Fatalf("nothing to draft: %v %v", added, notes)
	}
}

func TestFetchReportsGoogleErrorsByKind(t *testing.T) {
	srv, _ := fakePricing(t)
	bad := &Client{HTTP: srv.Client(), Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "wrong"}), Endpoint: srv.URL}
	_, err := Fetch(context.Background(), bad, testAccount, testService, time.Now())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("refused: %v", err)
	}
	srv.Close()
	good := &Client{HTTP: srv.Client(), Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: testToken}), Endpoint: srv.URL}
	if _, err := Fetch(context.Background(), good, testAccount, testService, time.Now()); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("unreachable: %v", err)
	}
}
