package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// batchFixture is a surface that serves model-v1 and model-v2, to a caller who
// may use both.
type batchFixture struct {
	*mediaFixture
	t    *testing.T
	sent int
	file string // the last upload
}

func newBatchFixture(t *testing.T, provider modelapi.Provider, protocol string, auth *toolcredential.Auth, ops ...string) *batchFixture {
	t.Helper()
	var bindings []QuotaBinding
	for _, op := range ops {
		for _, model := range []string{"", "model-v1"} {
			bindings = append(bindings, QuotaBinding{ID: op + model, OperationID: op, Model: model, Profile: quotaProfileRequests, Meters: map[string]string{"requests": "requests"}})
		}
	}
	m := newMediaFixture(t, provider, protocol, auth, ops, bindings, nil, []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Denominator: 1}}, nil)
	m.saveSurface(t, "model-v1", "model-v2")
	m.scopes = []string{"llm:surface:surface:*", "llm:model:model-v1", "llm:model:model-v2"}
	m.handler.Elevations = elevation.NewStore(m.resources)
	return &batchFixture{mediaFixture: m, t: t}
}

func newOpenAIBatchFixture(t *testing.T) *batchFixture {
	return newBatchFixture(t, modelapi.Provider{ID: modelapi.ProviderOpenAI}, modelapi.ProtocolOpenAIBatches, bearerRef, "openai.v1.files-create", "openai.v1.batches-create")
}

// send posts a request, which the provider answers with a new object.
func (f *batchFixture) send(path, contentType string, body []byte) *httptest.ResponseRecorder {
	f.sent++
	f.route("POST", path, mediaRoute{200, "application/json", fmt.Appendf(nil, `{"id":"object-%d","status":"validating","processing_status":"in_progress"}`, f.sent), false})
	return f.call(f.t, "POST", path, "", contentType, body)
}

func (f *batchFixture) messages(models ...string) *httptest.ResponseRecorder {
	items := make([]string, len(models))
	for i, model := range models {
		items[i] = fmt.Sprintf(`{"custom_id":"r%d","params":{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":"x"}]}}`, i, model)
	}
	return f.send("/v1/messages/batches", "application/json", []byte(`{"requests":[`+strings.Join(items, ",")+`]}`))
}

func (f *batchFixture) upload(models ...string) *httptest.ResponseRecorder {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("purpose", "batch")
	file, _ := form.CreateFormFile("file", "in.jsonl")
	for i, model := range models {
		_, _ = fmt.Fprintf(file, `{"custom_id":"r%d","method":"POST","url":"/v1/chat/completions","body":{"model":%q,"messages":[]}}`+"\n", i, model)
	}
	_ = form.Close()
	w := f.send("/v1/files", form.FormDataContentType(), body.Bytes())
	f.file = fmt.Sprintf("object-%d", f.sent)
	return w
}

// create makes a batch of the last upload.
func (f *batchFixture) create() *httptest.ResponseRecorder {
	return f.send("/v1/batches", "application/json", fmt.Appendf(nil, `{"input_file_id":%q,"endpoint":"/v1/chat/completions","completion_window":"24h"}`, f.file))
}

// policy stores a policy about every caller.
func (f *batchFixture) policy(id, defaultEffect string, rules ...accesspolicy.Rule) {
	for i := range rules {
		rules[i].Subjects.Any = true
	}
	putAccessPolicy(f.t, f.resources, accesspolicy.Policy{
		ID: id, Scope: accesspolicy.Scope{Kind: accesspolicy.ScopeTenant}, Planes: []string{accesspolicy.PlaneModel},
		Mode: accesspolicy.ModeEnforce, DefaultEffect: defaultEffect, Rules: rules,
	})
}

func modelRule(effect string, models ...string) accesspolicy.Rule {
	return accesspolicy.Rule{ID: effect, Effect: effect, Targets: accesspolicy.TargetSpec{Models: models}}
}

// pending is the request for an approval that nobody has decided, the only one.
func (f *batchFixture) pending() elevation.Request {
	f.t.Helper()
	requests, err := f.handler.Elevations.List(f.t.Context(), "tenant", elevation.Filter{Status: elevation.StatusPending})
	if err != nil || len(requests) != 1 {
		f.t.Fatalf("%d requests for an approval, want 1: %v", len(requests), err)
	}
	return requests[0]
}

func (f *batchFixture) approve(roles ...string) error {
	f.t.Helper()
	_, err := f.handler.Elevations.Approve(f.t.Context(), "tenant", f.pending().ID, elevation.Approver{PrincipalID: "approver", Roles: roles}, "fine", f.now)
	return err
}

// refused checks the answer and that the provider was not called.
func (f *batchFixture) refused(what, code, text string, send func() *httptest.ResponseRecorder) {
	f.t.Helper()
	before := f.calls.Load()
	if w := send(); w.Header().Get("X-Aiplex-Error-Code") != code || !strings.Contains(w.Body.String(), text) || f.calls.Load() != before {
		f.t.Errorf("%s: %d %s %s, calls to the provider: %d", what, w.Code, w.Header().Get("X-Aiplex-Error-Code"), w.Body, f.calls.Load()-before)
	}
}

func (f *batchFixture) accepted(what string, send func() *httptest.ResponseRecorder) {
	f.t.Helper()
	before := f.calls.Load()
	if w := send(); w.Code != 200 || f.calls.Load() != before+1 {
		f.t.Errorf("%s: %d %s, calls to the provider: %d", what, w.Code, w.Body, f.calls.Load()-before)
	}
}

// A batch needs the caller's rights for every model of its items, like the
// same messages sent one by one.
func TestBatchNeedsTheRightsForEachOfItsModels(t *testing.T) {
	for name, test := range map[string]struct {
		fixture func(*testing.T) *batchFixture
		send    func(*batchFixture, ...string) *httptest.ResponseRecorder
	}{
		"items in the request": {newMessageBatchFixture, (*batchFixture).messages},
		"items in a file":      {newOpenAIBatchFixture, (*batchFixture).upload},
	} {
		t.Run(name, func(t *testing.T) {
			f := test.fixture(t)
			one := func() *httptest.ResponseRecorder { return test.send(f, "model-v1", "model-v1") }
			two := func() *httptest.ResponseRecorder { return test.send(f, "model-v1", "model-v2") }
			f.accepted("both models", two)

			f.scopes = []string{"llm:surface:surface:*", "llm:model:model-v1"}
			f.accepted("the granted model", one)
			f.refused("a model without a grant", "ACTION_DENIED", "llm:model:model-v2", two)

			f.scopes = []string{"llm:surface:surface:*", "llm:model:*"}
			f.policy("models", "", modelRule(accesspolicy.EffectDeny, "model-v2"))
			f.accepted("a model that no rule denies", one)
			f.refused("a denied model", "ACCESS_POLICY_DENIED", `model "model-v2": `, two)

			f.policy("models", accesspolicy.EffectDeny, modelRule(accesspolicy.EffectAllow, "model-v1"))
			f.accepted("the only allowed model", one)
			f.refused("a model that no rule allows", "ACCESS_POLICY_DENIED", `model "model-v2": `, two)
		})
	}
}

// The rights of the caller can change between the upload of a file and the
// batch, and a file can have been uploaded by a version that did not read it.
func TestBatchOfAFileAsksForItsModelsAgain(t *testing.T) {
	f := newOpenAIBatchFixture(t)
	f.accepted("upload", func() *httptest.ResponseRecorder { return f.upload("model-v1", "model-v2") })
	f.sent-- // the provider gives out the same ID again
	if w := f.upload("model-v1"); w.Header().Get("X-Aiplex-Error-Code") != "OWNERSHIP_UNAVAILABLE" {
		t.Errorf("another file under the same ID: %d %s", w.Code, w.Body)
	}
	f.accepted("batch", f.create)

	f.scopes = []string{"llm:surface:surface:*", "llm:model:model-v1"}
	f.refused("without the grant for a model of the file", "ACTION_DENIED", "llm:model:model-v2", f.create)

	f.scopes = []string{"llm:surface:surface:*", "llm:model:*"}
	f.policy("models", "", modelRule(accesspolicy.EffectDeny, "model-v2"))
	f.refused("with a model of the file denied", "ACCESS_POLICY_DENIED", `model "model-v2": `, f.create)
	deleteAccessPolicy(t, f.resources, "models")
	f.accepted("batch, once the policy is gone", f.create)

	owners, err := f.resources.List(context.Background(), "tenant", "model-resource-owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range owners {
		var owner modelapi.Owner // what 2.2.0 writes
		if err = json.Unmarshal(record.Spec, &owner); err != nil {
			t.Fatal(err)
		}
		record.Spec, _ = json.Marshal(owner)
		if _, err = f.resources.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: record.Kind, ID: record.ID, Spec: record.Spec}, record.Revision); err != nil {
			t.Fatal(err)
		}
	}
	f.refused("with a file of 2.2.0", "INVALID_REQUEST", "upload the file again", f.create)
}

// One request has one approval, also when rules of two policies ask for it: a
// grant is spent on its first use, so a caller could never present two.
func TestBatchNeedsOneApprovalForItsModels(t *testing.T) {
	f := newMessageBatchFixture(t)
	for model, role := range map[string]string{"model-v1": "deployer", "model-v2": "admin"} {
		rule := modelRule(accesspolicy.EffectRequireApproval, model)
		rule.Approval = &accesspolicy.ApprovalSpec{ApproverRoles: []string{role}, MaxUses: 1}
		f.policy(model, "", rule)
	}
	both := func() *httptest.ResponseRecorder { return f.messages("model-v1", "model-v2") }
	f.refused("before the approval", "APPROVAL_REQUIRED", "models model-v1, model-v2: ", both)
	for _, role := range []string{"deployer", "admin"} {
		if err := f.approve(role); !errors.Is(err, elevation.ErrForbidden) {
			t.Fatalf("an approver for one of the two models: %v", err)
		}
	}
	if err := f.approve("deployer", "admin"); err != nil {
		t.Fatal(err)
	}
	f.refused("another batch", "APPROVAL_REQUIRED", "", func() *httptest.ResponseRecorder { return f.messages("model-v2", "model-v1") })
	f.accepted("the approved batch", both)
	f.refused("the same batch once more", "APPROVAL_REQUIRED", "", both)
}

// An approver reads which models a batch runs on. A list that is too long ends with a
// name and says how many follow.
func TestApprovalNamesTheModelsOfABatch(t *testing.T) {
	f := newMessageBatchFixture(t)
	models := make([]string, 100)
	for i := range models {
		models[i] = fmt.Sprintf("model-%03d", i)
	}
	f.saveSurface(t, models...)
	f.scopes = []string{"llm:surface:surface:*", "llm:model:*"}
	f.policy("models", "", modelRule(accesspolicy.EffectRequireApproval, "model-*"))
	f.refused("before the approval", "APPROVAL_REQUIRED", "", func() *httptest.ResponseRecorder { return f.messages(models...) })
	if got := f.pending().Justification; !strings.HasPrefix(got, "models model-000, model-001, ") || !strings.Contains(got, ", model-045 and 54 more: ") {
		t.Errorf("the approver reads %q", got)
	}
}

// The upload of a batch file runs no model. The batch asks for the approvals that are
// only about its models. A rule that is about the upload asks there, whatever else it
// selects.
func TestUploadLeavesTheApprovalOfItsModelsToTheBatch(t *testing.T) {
	const allow, deny, ask = accesspolicy.EffectAllow, accesspolicy.EffectDeny, accesspolicy.EffectRequireApproval
	files := []string{accesspolicy.BatchFileUpload}
	when := func(condition string) accesspolicy.Rule {
		return accesspolicy.Rule{ID: "condition", Effect: ask, When: condition}
	}
	model := modelRule(ask, "model-v2")
	others := accesspolicy.Rule{ID: "others", Effect: deny, When: `!(model.id in ["model-v1", "model-v2"])`}
	upload := accesspolicy.Rule{ID: "upload", Effect: ask, Targets: accesspolicy.TargetSpec{Operations: files}}
	uploadOfModel := accesspolicy.Rule{ID: "upload", Effect: ask, Targets: accesspolicy.TargetSpec{Operations: files, Models: []string{"model-v2"}}}
	call := accesspolicy.Rule{ID: "call", Effect: ask, Targets: accesspolicy.TargetSpec{Any: true}}
	for name, test := range map[string]struct {
		policies      map[string][]accesspolicy.Rule // by the default effect
		upload, batch string                         // the rule that asks
	}{
		"a model":                          {map[string][]accesspolicy.Rule{allow: {model}}, "", ask},
		"a model, other calls denied":      {map[string][]accesspolicy.Rule{deny: {modelRule(allow, "model-v1"), model}}, "", ask},
		"a model, other models denied":     {map[string][]accesspolicy.Rule{allow: {model, others}}, "", ask},
		"every model but one":              {map[string][]accesspolicy.Rule{allow: {when(`!(model.id in ["model-v1"])`)}}, "", "condition"},
		"models from a table":              {map[string][]accesspolicy.Rule{allow: {when(`{"model-v1": false, "model-v2": true}[model.id]`)}}, "", "condition"},
		"uploads, other calls denied":      {map[string][]accesspolicy.Rule{allow: {upload}, deny: {modelRule(allow, "model-*")}}, "upload", ""},
		"uploads of a model":               {map[string][]accesspolicy.Rule{allow: {uploadOfModel}}, "upload", ""},
		"uploads of a model, as condition": {map[string][]accesspolicy.Rule{allow: {when(`request.path.endsWith("/files") && model.id == "model-v2"`)}}, "condition", ""},
		"uploads, and a model":             {map[string][]accesspolicy.Rule{allow: {upload, model}}, "upload", ask},
		"every call":                       {map[string][]accesspolicy.Rule{allow: {call}}, "call", "call"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOpenAIBatchFixture(t)
			for effect, rules := range test.policies {
				f.policy(effect, effect, rules...)
			}
			for _, step := range []struct {
				what, rule string
				send       func() *httptest.ResponseRecorder
			}{
				{"the upload", test.upload, func() *httptest.ResponseRecorder { return f.upload("model-v1", "model-v2") }},
				{"the batch", test.batch, f.create},
			} {
				if step.rule != "" {
					f.refused(step.what, "APPROVAL_REQUIRED", "", step.send)
					if needs := f.pending().ApproverRequirements; len(needs) != 1 || needs[0].RuleID != step.rule {
						t.Errorf("%s asks for %+v, want the rule %s", step.what, needs, step.rule)
					}
					if err := f.approve("admin"); err != nil {
						t.Fatal(err)
					}
				}
				f.accepted(step.what, step.send)
			}
		})
	}
}

// The approver of an upload reads the models of the file, and the approval is not good for
// a file on others.
func TestApprovalOfAnUploadIsForItsModels(t *testing.T) {
	f := newOpenAIBatchFixture(t)
	f.policy("uploads", "", accesspolicy.Rule{ID: "upload", Effect: accesspolicy.EffectRequireApproval, Targets: accesspolicy.TargetSpec{Operations: []string{accesspolicy.BatchFileUpload}}})
	both := func() *httptest.ResponseRecorder { return f.upload("model-v1", "model-v2") }
	f.refused("before the approval", "APPROVAL_REQUIRED", "models model-v1, model-v2: ", both)
	if err := f.approve("admin"); err != nil {
		t.Fatal(err)
	}
	f.refused("a file on another model", "APPROVAL_REQUIRED", "", func() *httptest.ResponseRecorder { return f.upload("model-v2") })
	f.accepted("the approved file", both)
}

func newMessageBatchFixture(t *testing.T) *batchFixture {
	return newBatchFixture(t, modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"}, modelapi.ProtocolAnthropicBatches, anthropicRef, "anthropic.message-batches-create", "anthropic.message-batches-results")
}

// A budget for one of the models counts the batch. The upload runs no model: a
// token budget would refuse it for good, because an upload has no tokens.
func TestBatchIsAccountedToEachOfItsModels(t *testing.T) {
	f := newOpenAIBatchFixture(t)
	budget := func(id string, models ...string) budgets.Budget {
		b := reqBudget(id, "", id, "10", "engineering")
		b.Members.Models = models
		return b
	}
	tree, err := budgets.NewTree([]budgets.Budget{budget("everything"), budget("v1", "model-v1"), budget("v2", "model-v2"), budget("v3", "model-v3")})
	if err != nil {
		t.Fatal(err)
	}
	f.host.SetBudgets(&staticBudgets{tree: tree})
	for _, test := range []struct {
		models, budgets []string
	}{
		{[]string{"model-v1"}, []string{"everything", "v1"}},
		{[]string{"model-v1", "model-v2"}, []string{"everything", "v1", "v2"}},
	} {
		f.accepted("upload", func() *httptest.ResponseRecorder { return f.upload(test.models...) })
		f.accepted("batch", f.create)
		for op, want := range map[string][]string{"openai.v1.files-create": {"everything"}, "openai.v1.batches-create": test.budgets} {
			records := f.ledger()
			record := records[slices.IndexFunc(records, func(r usageledger.Record) bool { return r.Operation == op })]
			slices.Sort(record.BudgetIDs)
			if !slices.Equal(record.BudgetIDs, want) {
				t.Errorf("%s of %v counts on the budgets %v, want %v", op, test.models, record.BudgetIDs, want)
			}
		}
	}
}
