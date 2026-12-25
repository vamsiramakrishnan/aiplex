package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

// What a caller made at a provider stays usable for this caller after an
// operator has saved the surface, and for nobody else.
func TestCallersKeepWhatTheyMadeWhenASurfaceIsSaved(t *testing.T) {
	type request func(*batchFixture) *httptest.ResponseRecorder
	create := func(path, body string) request {
		return func(f *batchFixture) *httptest.ResponseRecorder {
			return f.send(path, "application/json", []byte(body))
		}
	}
	// use asks for what the path names.
	use := func(method, path string) request {
		return func(f *batchFixture) *httptest.ResponseRecorder {
			answer := fmt.Sprintf(`{"id":%q,"status":"in_progress","processing_status":"in_progress"}`, regexp.MustCompile("object-[0-9]").FindString(path))
			f.route(method, path, mediaRoute{200, "application/json", []byte(answer), false})
			return f.call(f.t, method, path, "", "", nil)
		}
	}
	openai := modelapi.Provider{ID: modelapi.ProviderOpenAI}
	for name, test := range map[string]struct {
		fixture func(*testing.T) *batchFixture
		made    []request // the provider names what they make object-1, object-2 and so on
		used    []request
	}{
		"OpenAI responses": {
			func(t *testing.T) *batchFixture {
				return newBatchFixture(t, openai, modelapi.ProtocolOpenAIResponses, bearerRef, "openai.v1.responses", "openai.v1.responses-retrieve", "openai.v1.responses-cancel")
			},
			[]request{create("/v1/responses", `{"model":"model-v1","input":"x"}`)},
			[]request{
				use("GET", "/v1/responses/object-1"),
				use("POST", "/v1/responses/object-1/cancel"),
				create("/v1/responses", `{"model":"model-v1","input":"x","previous_response_id":"object-1"}`),
			},
		},
		"OpenAI files and batches": {
			func(t *testing.T) *batchFixture {
				return newBatchFixture(t, openai, modelapi.ProtocolOpenAIBatches, bearerRef, "openai.v1.files-create", "openai.v1.files-content", "openai.v1.batches-create", "openai.v1.batches-get", "openai.v1.batches-cancel")
			},
			[]request{func(f *batchFixture) *httptest.ResponseRecorder { return f.upload("model-v1") }, (*batchFixture).create},
			[]request{
				use("GET", "/v1/files/object-1/content"),
				use("GET", "/v1/batches/object-2"),
				use("POST", "/v1/batches/object-2/cancel"),
				(*batchFixture).create,
			},
		},
		"Anthropic batches": {
			func(t *testing.T) *batchFixture {
				return newBatchFixture(t, modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"}, modelapi.ProtocolAnthropicBatches, anthropicRef,
					"anthropic.message-batches-create", "anthropic.message-batches-get", "anthropic.message-batches-cancel", "anthropic.message-batches-results")
			},
			[]request{func(f *batchFixture) *httptest.ResponseRecorder { return f.messages("model-v1") }},
			[]request{
				use("GET", "/v1/messages/batches/object-1"),
				use("GET", "/v1/messages/batches/object-1/results"),
				use("POST", "/v1/messages/batches/object-1/cancel"),
			},
		},
		"Gemini caches and interactions": {
			func(t *testing.T) *batchFixture {
				return newBatchFixture(t, modelapi.Provider{ID: modelapi.ProviderGeminiDeveloper}, modelapi.ProtocolGoogleGenAI, geminiKeyRef,
					"gemini.models.generateContent", "gemini.cachedContents.create", "gemini.cachedContents.get", "gemini.interactions.create", "gemini.interactions.get")
			},
			[]request{
				create("/v1beta/cachedContents", `{"model":"models/model-v1","contents":[]}`),
				create("/v1beta/interactions", `{"model":"model-v1","input":"x"}`),
			},
			[]request{
				use("GET", "/v1beta/cachedContents/object-1"),
				create("/v1beta/models/model-v1:generateContent", `{"contents":[],"cachedContent":"cachedContents/object-1"}`),
				use("GET", "/v1beta/interactions/object-2"),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := test.fixture(t)
			for _, send := range test.made {
				if w := send(f); w.Code != 200 {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
			}
			f.saveSurface(t)
			f.saveSurface(t, "model-v1", "model-v2", "model-v3")

			owner := f.identity
			f.identity = quotaHostTestIdentity(t, f.now, func(claims map[string]any) { claims["sub"] = "somebody-else" })
			calls := f.calls.Load()
			for i, send := range test.used {
				if w := send(f); w.Code != 403 || f.calls.Load() != calls {
					t.Errorf("request %d of somebody else: %d %s, calls to the provider: %d", i, w.Code, w.Body, f.calls.Load()-calls)
				}
			}
			f.identity = owner
			for i, send := range test.used {
				if w := send(f); w.Code != 200 {
					t.Errorf("request %d: %d %s", i, w.Code, w.Body)
				}
			}
		})
	}
}

// Replicas of 2.2.0 have the revision of the surface in the key. They find what
// this version writes, and it finds what they wrote.
func TestOwnersAreSharedWithTheLastRelease(t *testing.T) {
	const key = "617fbabb9e578cf19df94c9a19257ecaa7c622c5b132af50e248077fa276f6fb" // sha256 of ["surface@7","batch","batch_1"]
	alice := modelapi.Owner{TenantID: "tenant", PrincipalID: "alice", SurfaceID: "surface"}
	bob := alice
	bob.PrincipalID = "bob"
	batch := modelapi.Resource{Kind: "batch", ID: "batch_1"}

	store := resources.NewMemoryStore()
	at := func(revision uint64) resourceOwnership { return resourceOwnership{store: store, revision: revision} }
	if err := at(7).Bind(t.Context(), alice, batch); err != nil {
		t.Fatal(err)
	}
	record, err := store.Get(t.Context(), "tenant", "model-resource-owner", key)
	if err != nil || string(record.Spec) != `{"TenantID":"tenant","PrincipalID":"alice","SurfaceID":"surface"}` {
		t.Fatalf("for 2.2.0: %s %v", record.Spec, err)
	}

	store = resources.NewMemoryStore()
	record.Revision = 0
	if _, err = store.Put(t.Context(), record, 0); err != nil {
		t.Fatal(err)
	}
	for revision, want := range map[uint64]error{7: nil, 8: nil, 26: nil, 27: resources.ErrNotFound} {
		if err = at(revision).Check(t.Context(), alice, batch); !errors.Is(err, want) {
			t.Errorf("at revision %d: %v, want %v", revision, err, want)
		}
		if at(revision).Check(t.Context(), bob, batch) == nil {
			t.Errorf("at revision %d the batch belongs to bob as well", revision)
		}
	}
}

// A provider that lets clients choose an ID, or gives one out twice, does not
// hand the resource of one caller to another.
func TestResourceStaysWithItsFirstOwner(t *testing.T) {
	store := resources.NewMemoryStore()
	at := func(revision uint64) resourceOwnership { return resourceOwnership{store: store, revision: revision} }
	alice := modelapi.Owner{TenantID: "tenant", PrincipalID: "alice", SurfaceID: "surface"}
	bob, elsewhere := alice, alice
	bob.PrincipalID, elsewhere.SurfaceID = "bob", "other"
	response := modelapi.Resource{Kind: "response", ID: "resp_1"}
	for _, revision := range []uint64{1, 1, 2} { // each event of a stream names its response
		if err := at(revision).Bind(t.Context(), alice, response); err != nil {
			t.Fatalf("at revision %d: %v", revision, err)
		}
	}
	for _, revision := range []uint64{1, 2, 3} {
		if at(revision).Bind(t.Context(), bob, response) == nil {
			t.Fatalf("at revision %d bob took the response", revision)
		}
		if err := at(revision).Check(t.Context(), alice, response); err != nil {
			t.Fatalf("at revision %d alice lost the response: %v", revision, err)
		}
	}
	if err := at(1).Bind(t.Context(), elsewhere, response); err != nil {
		t.Fatalf("the same ID on another surface: %v", err)
	}
}

// A follow-up goes to the backend that holds the conversation.
func TestRoutedFollowUpFindsItsBackendAfterTheSurfaceIsSaved(t *testing.T) {
	f := newRouteFixture(t)
	surface, err := f.store.Get(t.Context(), "tenant", "model-surface", "b")
	if err != nil {
		t.Fatal(err)
	}
	owner := modelapi.Owner{TenantID: "tenant", PrincipalID: "alice", SurfaceID: "b"}
	if err = (resourceOwnership{f.store, surface.Revision}).Bind(t.Context(), owner, modelapi.Resource{Kind: "response", ID: "resp_now"}); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(owner)
	old := resources.Record{TenantID: "tenant", Kind: "model-resource-owner", ID: earlierOwnershipID("b", surface.Revision, modelapi.Resource{Kind: "response", ID: "resp_old"}), Spec: spec}
	if _, err = f.store.Put(t.Context(), old, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Put(t.Context(), surface, surface.Revision); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		caller, response string
		found            bool
	}{
		{"alice", "resp_now", true}, {"alice", "resp_old", true}, {"alice", "resp_unknown", false}, {"bob", "resp_now", false}, {"bob", "resp_old", false},
	} {
		x := &routeExchange{
			h: f.h, tenant: "tenant", principal: test.caller, stateful: true,
			in:       accessPointClientRequest{data: []byte(`{"previous_response_id":"` + test.response + `"}`)},
			backends: backends("a/m", "b/m-b"),
			policy:   (&routing.Routing{}).Effective(),
		}
		if order := x.prepareBackendOrder(t.Context()); test.found != (len(order) == 1 && order[0].Index == 1 && order[0].Reason == "state_owner") {
			t.Errorf("%s, %s: %v", test.caller, test.response, order)
		}
	}

	surfaces, err := f.store.List(t.Context(), "tenant", "model-surface")
	if err != nil {
		t.Fatal(err)
	}
	counted := &countingResourceStore{Store: f.store}
	f.h.Store = counted
	owning := f.h.owningSurfaces(t.Context(), "tenant", "alice", modelapi.Resource{Kind: "response", ID: "resp_now"}, surfaces)
	if reads := counted.gets.Load(); len(owning) != 1 || len(surfaces) != 2 || reads != 2 {
		t.Errorf("a present record: %d of %d surfaces after %d reads, want one read for each surface", len(owning), len(surfaces), reads)
	}
}
