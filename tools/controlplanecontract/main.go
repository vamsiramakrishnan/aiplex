// Command controlplanecontract emits the reviewed OpenAPI boundary used by SDKs
// and Console. Runtime Go DTOs remain authoritative; jsonschema-go derives their
// fields, and this manifest supplies HTTP operations and compatibility metadata.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/sandboxplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type object = map[string]any

type record[T any] struct {
	TenantID string `json:"tenant_id"`
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Spec     T      `json:"spec"`
}

// If-Match semantics an operation declares. An operation that takes no If-Match
// leaves the field empty.
const (
	// ifMatchCreateOrReplace is a PUT: an absent or 0 header creates, a positive
	// revision replaces the record only if it is still current.
	ifMatchCreateOrReplace = "create-or-replace"
	// ifMatchRequired is a write on an existing record: a missing or 0 header is
	// 428 REVISION_REQUIRED, a stale one is 409 REVISION_CONFLICT.
	ifMatchRequired = "required"
)

// precondition is one refusal an operation can send before it changes
// anything. Each code is one the handler sends for that operation.
type precondition struct {
	Code   string `json:"code"`
	Status int    `json:"status"`
	When   string `json:"when"`
}

type operation struct {
	ID, Method, Path, Access string
	Response, Request        string
	// Go, Python and TypeScript name the client method for each language. An
	// empty name means that client has no convenience method for the operation
	// yet; the shared transports still carry it.
	Go, Python, TypeScript string
	Description            string
	Query                  []string
	// Headers lists non-If-Match request headers (such as Idempotency-Key or X-Request-Id).
	Headers []string
	// ContentType overrides application/json on the success response (e.g. application/x-ndjson).
	ContentType string
	// IfMatch is the If-Match semantics: empty, ifMatchCreateOrReplace or
	// ifMatchRequired.
	IfMatch string
	// NoIfMatch marks a caller-session DELETE that intentionally has no CAS If-Match header.
	NoIfMatch bool
	// TenantUnscoped marks deployment-scoped or public endpoints where x-aiplex-tenant-scoped is false.
	TenantUnscoped bool
	// AllowBudgetAdjuster supplements the base access class with a grant on
	// the exact tenant and budget. It never applies to override groups.
	AllowBudgetAdjuster bool
	// ETag is set when a success response carries the quoted revision.
	ETag bool
	// Success overrides the success status (200, or 204 for DELETE).
	Success string
	// Preconditions lists the refusals the operation documents, emitted as
	// x-aiplex-preconditions. Operations that predate the list leave it empty.
	Preconditions []precondition
}

var (
	refuseStale     = precondition{"REVISION_CONFLICT", 409, "If-Match is not the current revision."}
	refuseRequired  = precondition{"REVISION_REQUIRED", 428, "If-Match is missing or 0."}
	refuseNotFound  = precondition{"NOT_FOUND", 404, "No record has this ID."}
	refuseBadSpec   = precondition{"INVALID_SPEC", 400, "The body is not a valid spec; details.field names the field."}
	refuseBadRev    = precondition{"INVALID_REVISION", 400, "If-Match is not a revision."}
	refuseRetired   = precondition{"FLEET_RING_RETIRED", 409, "The ring is retired; details.ring names it."}
	refuseBadPage   = precondition{"INVALID_PAGE", 400, "limit or cursor is not valid."}
	refuseStoreDown = precondition{"FLEET_UNAVAILABLE", 503, "The fleet resources cannot be read or written."}
)

func pre(list ...precondition) []precondition { return list }

var operations = []operation{
	{ID: "getSandboxPolicy", Method: "get", Path: "/api/v1/sandboxes/policy", Access: "operator", Response: "SandboxPolicy", Go: "GetSandboxPolicy", Python: "get_sandbox_policy", TypeScript: "getSandboxPolicy", ETag: true, Description: "Read the current tenant policy and its revision."},
	{ID: "putSandboxPolicy", Method: "put", Path: "/api/v1/sandboxes/policy", Access: "admin", Response: "SandboxPolicy", Request: "SandboxPolicy", IfMatch: ifMatchCreateOrReplace, Go: "PutSandboxPolicy", Python: "put_sandbox_policy", TypeScript: "putSandboxPolicy", ETag: true, Description: "Create the tenant policy at revision 0 or replace it with the current revision in If-Match. Existing reservations continue to count."},
	{ID: "listSandboxLeases", Method: "get", Path: "/api/v1/sandboxes/leases", Access: "operator", Response: "SandboxLeaseList", Go: "ListSandboxLeases", Python: "list_sandbox_leases", TypeScript: "listSandboxLeases", Description: "List outstanding reservations, including expired leases pending teardown. Administrators see all schedulers in the tenant."},
	{ID: "getSandboxLease", Method: "get", Path: "/api/v1/sandboxes/leases/{id}", Access: "operator", Response: "SandboxLease", Go: "GetSandboxLease", Python: "get_sandbox_lease", TypeScript: "getSandboxLease", Description: "Read a lease including any final receipt. Administrators can inspect any scheduler in the tenant."},
	{ID: "admitSandbox", Method: "post", Path: "/api/v1/sandboxes/admit", Access: "operator", Response: "SandboxLease", Request: "SandboxRequest", Go: "AdmitSandbox", Python: "admit_sandbox", TypeScript: "admitSandbox", Description: "Preview eligibility for an attempt without holding capacity. Does not authorize a launch."},
	{ID: "reserveSandbox", Method: "post", Path: "/api/v1/sandboxes/reserve", Access: "operator", Response: "SandboxLease", Request: "SandboxRequest", Go: "ReserveSandbox", Python: "reserve_sandbox", TypeScript: "reserveSandbox", Description: "Hold tenant capacity for a scheduler attempt. Replaying an identical attempt returns its current lease, including a terminal result."},
	{ID: "activateSandbox", Method: "post", Path: "/api/v1/sandboxes/activate", Access: "operator", Response: "SandboxLease", Request: "SandboxRequest", Go: "ActivateSandbox", Python: "activate_sandbox", TypeScript: "activateSandbox", Description: "Bind the runtime ID to a reserved lease at its current generation."},
	{ID: "renewSandbox", Method: "post", Path: "/api/v1/sandboxes/renew", Access: "operator", Response: "SandboxLease", Request: "SandboxRequest", Go: "RenewSandbox", Python: "renew_sandbox", TypeScript: "renewSandbox", Description: "Extend an active lease from now, within the total lifetime limit. Use the new generation for subsequent operations."},
	{ID: "cancelSandbox", Method: "post", Path: "/api/v1/sandboxes/cancel", Access: "operator", Response: "SandboxLease", Request: "SandboxRequest", Go: "CancelSandbox", Python: "cancel_sandbox", TypeScript: "cancelSandbox", Description: "Request cancellation of this lease and its descendants. Each lease retains capacity until teardown is confirmed."},
	{ID: "settleSandbox", Method: "post", Path: "/api/v1/sandboxes/settle", Access: "operator", Response: "SandboxLease", Request: "SandboxRequest", Go: "SettleSandbox", Python: "settle_sandbox", TypeScript: "settleSandbox", Description: "Record a scheduler receipt for this generation. An unknown outcome retains capacity until administrator reconciliation."},
	{ID: "reconcileSandboxLease", Method: "post", Path: "/api/v1/sandboxes/reconcile", Access: "admin", Response: "SandboxLease", Request: "SandboxRequest", Go: "ReconcileSandboxLease", Python: "reconcile_sandbox_lease", TypeScript: "reconcileSandboxLease", Description: "Record administrator evidence of teardown for a tenant lease. A settled receipt cannot be replaced."},
	{ID: "listAccessPoints", Method: "get", Path: "/api/v1/access-points/", Access: "authenticated", Response: "AccessPointList", Go: "ListAccessPoints", Python: "list_access_points", TypeScript: "listAccessPoints", Description: "Operators receive full resource records; other admitted callers receive reduced views. limit or cursor opts into a page envelope; no paging keys retains the legacy array.", Query: []string{"limit", "cursor"}},
	{ID: "getAccessPoint", Method: "get", Path: "/api/v1/access-points/{id}", Access: "authenticated", Response: "AccessPointDetail", Go: "GetAccessPoint", Python: "get_access_point", TypeScript: "getAccessPoint", ETag: true},
	{ID: "simulateAccessPoint", Method: "post", Path: "/api/v1/access-points/{id}/simulate", Access: "admin", Request: "SimulationRequest", Response: "Simulation", Go: "SimulateAccessPoint", Python: "simulate_access_point", TypeScript: "simulateAccessPoint", Description: "Check a model with the signed-in administrator's grants and an optional draft access policy. Never calls a provider or reserves quota. A result of eligible does not authorize dispatch."},
	{ID: "putAccessPoint", Method: "put", Path: "/api/v1/access-points/{id}", Access: "admin", Response: "AccessPointRecord", Request: "AccessPoint", Go: "PutAccessPoint", Python: "put_access_point", TypeScript: "putAccessPoint", Description: "Create at revision 0 or replace the complete saved spec at its current revision. This is not a PATCH; omitted policy fields are removed. Unknown fields are rejected by this server version.", IfMatch: ifMatchCreateOrReplace},
	{ID: "deleteAccessPoint", Method: "delete", Path: "/api/v1/access-points/{id}", Access: "admin", Go: "DeleteAccessPoint", Python: "delete_access_point", TypeScript: "deleteAccessPoint", IfMatch: ifMatchRequired},
	{ID: "listBudgets", Method: "get", Path: "/api/v1/budgets/", Access: "operator", Response: "BudgetList", Go: "ListBudgets", Python: "list_budgets", TypeScript: "listBudgets", Query: []string{"limit", "cursor"}},
	{ID: "getBudget", Method: "get", Path: "/api/v1/budgets/{id}", Access: "operator", AllowBudgetAdjuster: true, Response: "BudgetRecord", Go: "GetBudget", Python: "get_budget", TypeScript: "getBudget", ETag: true},
	{ID: "putBudget", Method: "put", Path: "/api/v1/budgets/{id}", Access: "admin", Response: "BudgetRecord", Request: "Budget", Go: "PutBudget", Python: "put_budget", TypeScript: "putBudget", IfMatch: ifMatchCreateOrReplace},
	{ID: "deleteBudget", Method: "delete", Path: "/api/v1/budgets/{id}", Access: "admin", Go: "DeleteBudget", Python: "delete_budget", TypeScript: "deleteBudget", IfMatch: ifMatchRequired},
	{ID: "getBudgetStatus", Method: "get", Path: "/api/v1/budgets/{id}/status", Access: "authenticated", Response: "BudgetStatus", Go: "GetBudgetStatus", Python: "get_budget_status", TypeScript: "getBudgetStatus", Query: []string{"scope_key", "model", "include_top_spenders", "include_zero_usage_seats", "roster_id"}, Description: "Top spenders and zero-usage seats are summed from the usage ledger, which takes longer the more calls the window holds. Both need the admin role."},
	{ID: "previewBudget", Method: "post", Path: "/api/v1/budgets/preview", Access: "admin", Response: "BudgetPreview", Request: "BudgetPreviewRequest", Go: "PreviewBudgets", Python: "preview_budget", TypeScript: "previewBudget"},
	{ID: "queryUsageRecords", Method: "get", Headers: []string{api.InspectionViewHeader}, Path: "/api/v1/usage/records", Access: "authenticated", Response: "UsagePage", Go: "QueryUsageRecords", Python: "list_usage_records", TypeScript: "listUsageRecords"},
	{ID: "getUsageRecord", Method: "get", Headers: []string{api.InspectionViewHeader}, Path: "/api/v1/usage/records/{id}", Access: "authenticated", Response: "UsageRecordDetail", Go: "GetUsageLedgerRecord", Python: "get_usage_record", TypeScript: "getUsageRecord"},
	{ID: "summarizeUsage", Method: "get", Path: "/api/v1/usage/summary", Access: "authenticated", Response: "UsageSummary", Go: "SummarizeUsage", Python: "usage_summary", TypeScript: "usageSummary"},
	{ID: "explainRequest", Method: "get", Headers: []string{api.InspectionViewHeader}, Path: "/api/v1/usage/requests/{id}/explanation", Access: "authenticated", Response: "RequestExplanation", Go: "ExplainRequest", Python: "explain_request", TypeScript: "explainRequest"},
	{ID: "inspectionCoverage", Method: "get", Path: "/api/v1/inspection/coverage", Access: "authenticated", Response: "InspectionCoverage", Go: "InspectionCoverage", Python: "inspection_coverage", TypeScript: "inspectionCoverage"},
	{ID: "previewInspection", Method: "get", Headers: []string{api.InspectionViewHeader}, Path: "/api/v1/inspection/preview", Access: "operator", Response: "InspectionPreview", Go: "PreviewInspection", Python: "preview_inspection", TypeScript: "previewInspection", Query: []string{"surface", "connection", "access_point", "model"}},
	{ID: "listCapabilities", Method: "get", Path: "/api/v1/modules/capabilities", Access: "authenticated", Response: "CapabilityList", Go: "ListCapabilities", Python: "list_capabilities", TypeScript: "listCapabilities", Description: "Availability is explanatory metadata, never authorization. Missing or unavailable capability data must not enable an action."},
	{ID: "listAccessPolicies", Method: "get", Path: "/api/v1/policies/", Access: "operator", Response: "AccessPolicyList", Go: "ListPolicies", Python: "list_policies", TypeScript: "listPolicies", Query: []string{"limit", "cursor"}},
	{ID: "getAccessPolicy", Method: "get", Path: "/api/v1/policies/{id}", Access: "operator", Response: "AccessPolicyRecord", Go: "GetPolicy", Python: "get_policy", TypeScript: "getPolicy", ETag: true},
	{ID: "putAccessPolicy", Method: "put", Path: "/api/v1/policies/{id}", Access: "operator", Response: "AccessPolicyRecord", Request: "AccessPolicy", Go: "PutPolicy", Python: "put_policy", TypeScript: "putPolicy", Description: "Create at revision 0 or replace the complete access policy spec at its current revision.", IfMatch: ifMatchCreateOrReplace},
	{ID: "deleteAccessPolicy", Method: "delete", Path: "/api/v1/policies/{id}", Access: "operator", Go: "DeletePolicy", Python: "delete_policy", TypeScript: "deletePolicy", IfMatch: ifMatchRequired},
	{ID: "explainAccessPolicy", Method: "post", Path: "/api/v1/policies/explain", Access: "operator", Response: "AccessPolicyStackDecision", Request: "AccessPolicyExplainRequest", Go: "ExplainPolicy", Python: "explain_policy", TypeScript: "explainPolicy", Description: "Dry-run the tenant access policy stack (optionally overlaying an unsaved candidate policy) without writing ledger records."},
	{ID: "projectAccessPolicies", Method: "post", Path: "/api/v1/policies/project", Access: "operator", Response: "AccessPolicyGroupProjection", Request: "AccessPolicyProjectRequest", Go: "ProjectPolicies", Python: "project_policies", TypeScript: "projectPolicies", Description: "Compute effective allowed and denied models for a single group against a saved access point."},
	{ID: "testAccessPolicy", Method: "post", Path: "/api/v1/policies/{id}/test", Access: "operator", Response: "AccessPolicyDecision", Request: "AccessPolicyTestRequest", Go: "TestPolicy", Python: "test_policy", TypeScript: "testPolicy", Description: "Dry-run a saved or inline access policy against synthetic request facts."},
	// Fleet. The Python and TypeScript names stay empty until the convenience
	// methods land; those clients reach these routes through their transports.
	{ID: "listFleetRings", Method: "get", Path: "/api/v1/fleet/rings", Access: "operator", Response: "FleetRingList", Go: "ListFleetRings", Query: []string{"limit", "cursor"}, Preconditions: pre(refuseBadPage)},
	{ID: "getFleetRing", Method: "get", Path: "/api/v1/fleet/rings/{id}", Access: "operator", Response: "FleetRingRecord", Go: "GetFleetRing", ETag: true, Preconditions: pre(refuseNotFound)},
	{ID: "putFleetRing", Method: "put", Path: "/api/v1/fleet/rings/{id}", Access: "admin", Response: "FleetRingRecord", Request: "FleetRing", Go: "PutFleetRing", IfMatch: ifMatchCreateOrReplace, ETag: true, Description: "Create at revision 0 or replace the complete ring at its current revision. Setting retired true takes the ring out of new rollouts, enrollments and moves; setting it false brings it back.", Preconditions: pre(refuseBadRev, refuseBadSpec, refuseStale, refuseStoreDown)},
	{ID: "deleteFleetRing", Method: "delete", Path: "/api/v1/fleet/rings/{id}", Access: "admin", Go: "DeleteFleetRing", IfMatch: ifMatchRequired, Description: "Removes a retired ring that no rollout (in any state) and no device lists.", Preconditions: pre(refuseRequired, refuseStale, refuseNotFound,
		precondition{"FLEET_RING_NOT_RETIRED", 409, "The ring is not retired; details.ring names it. Checked after If-Match."},
		precondition{"FLEET_RING_IN_USE", 409, "A rollout in any state, or an enrolled device, lists the ring, or the check could not be completed; details.ring names it."},
		refuseStoreDown)},
	{ID: "listFleetRollouts", Method: "get", Path: "/api/v1/fleet/rollouts", Access: "operator", Response: "FleetRolloutList", Go: "ListFleetRollouts", Query: []string{"limit", "cursor"}, Preconditions: pre(refuseBadPage)},
	{ID: "getFleetRollout", Method: "get", Path: "/api/v1/fleet/rollouts/{id}", Access: "operator", Response: "FleetRolloutRecord", Go: "GetFleetRollout", ETag: true, Preconditions: pre(refuseNotFound)},
	{ID: "putFleetRollout", Method: "put", Path: "/api/v1/fleet/rollouts/{id}", Access: "admin", Response: "FleetRolloutRecord", Request: "FleetRollout", Go: "PutFleetRollout", IfMatch: ifMatchCreateOrReplace, ETag: true, Description: "Without a positive If-Match this creates the rollout: it is saved as preparing, takes one claim per ring and operating system, and is activated in one revision-checked write (revision 2). Repeating the same create resumes an interrupted one. With If-Match it updates the editable fields of the rollout; the server owns status.", Preconditions: pre(refuseBadRev, refuseBadSpec, refuseStale,
		precondition{"FLEET_CONTENT_POLICY_UNKNOWN", 409, "Create only: content_policy does not match a stored hook policy, its current revision, a hook in it and a phase that hook runs on; details.reason says which."},
		precondition{"FLEET_RING_RETIRED", 409, "Create only: a ring in the rollout is retired; details.ring names it."},
		precondition{"FLEET_ROLLOUT_OVERLAP", 409, "Create only: another rollout that is not completed or rolled back covers a ring and operating system; details.ring and details.os name them."},
		precondition{"FLEET_ROLLOUT_EXISTS", 409, "Create only: a rollout with this ID and a different spec exists, or the same spec exists and has moved on; details.state names its state."},
		precondition{"FLEET_ROLLOUT_INTERRUPTED", 409, "Create only: the rollout could not finish activating; repeat the same create to resume it."},
		precondition{"FLEET_ROLLOUT_PREPARING", 409, "Update only: the rollout is still preparing; repeat the create to finish it."},
		precondition{"FLEET_ROLLOUT_IMMUTABLE", 409, "Update only: the body changes a field that cannot change, such as content_policy."},
		precondition{"NOT_FOUND", 404, "Update only: no rollout has this ID."},
		refuseStoreDown)},
	{ID: "deleteFleetRollout", Method: "delete", Path: "/api/v1/fleet/rollouts/{id}", Access: "admin", Go: "DeleteFleetRollout", IfMatch: ifMatchRequired, Description: "Removes a preparing, completed or rolled back rollout and releases its claims.", Preconditions: pre(refuseRequired, refuseStale, refuseNotFound,
		precondition{"FLEET_ROLLOUT_ACTIVE", 409, "The rollout is active, paused or rolling back."},
		refuseStoreDown)},
	{ID: "getFleetRolloutStatus", Method: "get", Path: "/api/v1/fleet/rollouts/{id}/status", Access: "operator", Response: "FleetRolloutReport", Go: "FleetRolloutStatus", Preconditions: pre(refuseNotFound, refuseStoreDown, precondition{"REVISION_CONFLICT", 409, "The rollout changed during the device scan. Read the report again."})},
	{ID: "decideFleetRollout", Method: "post", Path: "/api/v1/fleet/rollouts/{id}/decisions", Access: "admin", Response: "FleetDecisionResult", Request: "FleetDecisionRequest", Go: "DecideFleetRollout", IfMatch: ifMatchRequired, ETag: true, Description: "Apply one decision (promote, pause, resume, rollback or complete) to the rollout at its current revision. A promotion needs the gate of the ring it leaves to be met unless override_gate is set with a reason.", Preconditions: pre(refuseRequired, refuseStale, refuseNotFound,
		precondition{"FLEET_DECISION_INVALID", 400, "The body is not a valid decision; details.field names the field."},
		precondition{"FLEET_GATE_UNMET", 409, "A ring gate is not met; details.gate is the gate result."},
		precondition{"FLEET_TRANSITION_INVALID", 409, "The action is not allowed in the rollout's state, including every action while it is preparing; details.state and details.action say which."},
		precondition{"FLEET_ROLLBACK_UNAVAILABLE", 409, "A bundle has no previous_digest to roll back to."},
		refuseStoreDown)},
	{ID: "listFleetDevices", Method: "get", Path: "/api/v1/fleet/devices", Access: "operator", Response: "FleetDeviceList", Go: "ListFleetDevices", Query: []string{"limit", "cursor"}, Preconditions: pre(refuseBadPage)},
	{ID: "getFleetDevice", Method: "get", Path: "/api/v1/fleet/devices/{id}", Access: "operator", Response: "FleetDeviceDetail", Go: "GetFleetDevice", ETag: true, Preconditions: pre(refuseNotFound, refuseStoreDown)},
	{ID: "enrollFleetDevice", Method: "post", Path: "/api/v1/fleet/devices", Access: "admin", Response: "FleetDeviceRecord", Request: "FleetEnrollRequest", Go: "EnrollFleetDevice", ETag: true, Success: "201", Description: "Pins one agent identity binding to a device, a ring and an operating system. The device principal is derived from the binding; the body cannot supply it.", Preconditions: pre(refuseBadSpec,
		precondition{"FLEET_BINDING_NOT_FOUND", 400, "No such agent identity binding."},
		precondition{"FLEET_BINDING_DISABLED", 409, "The binding is disabled."},
		precondition{"FLEET_BINDING_UNSUITABLE", 409, "The binding does not name one workload principal."},
		precondition{"FLEET_DEVICE_ALREADY_ENROLLED", 409, "The binding's principal is already enrolled."},
		refuseRetired, refuseStoreDown)},
	{ID: "updateFleetDevice", Method: "put", Path: "/api/v1/fleet/devices/{id}", Access: "admin", Response: "FleetDeviceRecord", Request: "FleetDeviceUpdate", Go: "UpdateFleetDevice", IfMatch: ifMatchRequired, ETag: true, Description: "Moves an enrolled device to another ring or operating system at its current revision. It cannot create a device; enrollment is the POST.", Preconditions: pre(refuseRequired, refuseStale, refuseNotFound, refuseBadSpec, refuseRetired, refuseStoreDown)},
	{ID: "deleteFleetDevice", Method: "delete", Path: "/api/v1/fleet/devices/{id}", Access: "admin", Go: "DeleteFleetDevice", IfMatch: ifMatchRequired, Description: "Removes the device and, best effort, its current enrollment's evidence.", Preconditions: pre(refuseRequired, refuseStale, refuseNotFound, refuseStoreDown)},
	{ID: "submitFleetReceipt", Method: "post", Path: "/api/v1/fleet/receipts", Access: "authenticated", Response: "FleetReceiptResult", Request: "FleetReceipt", Go: "SubmitFleetReceipt", Description: "One device or developer receipt, keyed by receipt_id. Sending the same receipt again returns 200 with replayed true and applied false; the same receipt_id with a different body is FLEET_RECEIPT_CONFLICT. The tenant, device and developer come from the verified credential, never the body.", Preconditions: pre(
		precondition{"FLEET_RECEIPT_INVALID", 400, "The body is not a valid receipt; details.field names the field."},
		precondition{"FLEET_RECEIPT_CLOCK_SKEW", 400, "observed_at is more than five minutes ahead of the server."},
		precondition{"FLEET_RECEIPT_TOO_OLD", 400, "observed_at is more than 30 days old."},
		precondition{"FLEET_RECEIPT_CONFLICT", 409, "The receipt_id was already used for a different receipt."},
		precondition{"FLEET_DEVICE_CREDENTIAL_REQUIRED", 403, "A device receipt was not sent with the device's agent identity binding credential."},
		precondition{"FLEET_DEVICE_MISMATCH", 403, "device_id is not the caller's enrolled device."},
		precondition{"FLEET_DEVICE_BINDING_MISMATCH", 403, "The credential is not the agent identity binding the device was enrolled with."},
		precondition{"FLEET_DEVICE_NOT_ENROLLED", 403, "The caller is not an enrolled device, the enrollment predates agent identity bindings, or the device was removed or enrolled again while the receipt was recorded."},
		precondition{"FLEET_DEVELOPER_CREDENTIAL_REQUIRED", 403, "Developer evidence was not sent with a developer's own credential."},
		precondition{"FLEET_PRESENCE_REJECTED", 403, "The device is unknown or the presence code is not the current enrollment's."},
		precondition{"FLEET_DEVICE_NOT_IN_ROLLOUT", 409, "An inference or content-policy receipt for a device no activated rollout covers."},
		precondition{"FLEET_SIGN_IN_REQUIRED", 409, "An exchange receipt before a sign-in from this device."},
		precondition{"USAGE_LEDGER_UNAVAILABLE", 503, "The usage ledger cannot confirm the exchange."},
		precondition{"FLEET_EVIDENCE_BUSY", 503, "Concurrent receipts kept colliding; retry."},
		refuseStoreDown)},
}

func ref(name string) object { return object{"$ref": "#/components/schemas/" + name} }
func array(item any) object  { return object{"type": []string{"array", "null"}, "items": item} }

func main() {
	check := flag.Bool("check", false, "fail if the checked-in schema differs from runtime DTOs or operations")
	root := flag.String("root", ".", "repository root")
	flag.Parse()
	doc, err := build(*root)
	if err != nil {
		fatal(err)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fatal(err)
	}
	data = append(data, '\n')
	path := filepath.Join(*root, "schemas/control-plane/openapi.json")
	if *check {
		old, err := os.ReadFile(path)
		if err != nil {
			fatal(err)
		}
		if !bytes.Equal(old, data) {
			fatal(fmt.Errorf("control-plane schema is stale: run go run ./tools/controlplanecontract"))
		}
		fmt.Println("Control-plane schema matches runtime DTOs and operation manifest")
	} else {
		if err := os.WriteFile(path, data, 0644); err != nil {
			fatal(err)
		}
		fmt.Println("Wrote schemas/control-plane/openapi.json")
	}
}
func fatal(err error) { fmt.Fprintln(os.Stderr, err); os.Exit(1) }

var pathParamPattern = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)

func build(root string) (object, error) {
	filters, err := usageFilters(root)
	if err != nil {
		return nil, err
	}
	schemas, err := buildSchemas(root, filters)
	if err != nil {
		return nil, err
	}
	paths, err := buildPaths(filters)
	if err != nil {
		return nil, err
	}
	return object{
		"openapi": "3.1.0",
		"info": object{
			"title":       "AIPlex control-plane contract",
			"version":     "v1",
			"description": "Checked wire contract for access points, budgets, usage and errors. Runtime Go types and the reviewed operation manifest generate this artifact. It deliberately covers a declared subset of the API. Unknown usage/cost is never zero; money is an exact decimal or minor-unit string. Availability never authorizes an action.",
		},
		"paths": paths,
		"components": object{
			"schemas":         schemas,
			"securitySchemes": object{"bearerAuth": object{"type": "http", "scheme": "bearer"}},
		},
		"security": []object{{"bearerAuth": []string{}}},
	}, nil
}

// publishedTypes are the types that the contract describes, by the name of their
// schema.
func publishedTypes() map[string]reflect.Type {
	types := buildCoreTypes()
	addWave4Types(types)
	addEnterpriseTypes(types)
	return types
}

// typeSchemas describes the types whose wire form reflection alone gets wrong.
func typeSchemas() (*jsonschema.ForOptions, error) {
	opts := &jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[json.RawMessage]():             {},
		reflect.TypeFor[any]():                         {},
		reflect.TypeFor[int64]():                       {Type: "integer", Format: "int64"},
		reflect.TypeFor[uint64]():                      {Type: "integer", Format: "uint64", Minimum: jsonschema.Ptr(float64(0))},
		reflect.TypeFor[pricecatalog.Tier]():           priceCatalogTierSchema(),
		reflect.TypeFor[*modelapi.ModelCapabilities](): modelCapabilitiesSchema(),
		reflect.TypeFor[modelapi.ModelCapabilities]():  modelCapabilitiesSchema(),
	}}
	if err := addDerivedDecimalSchemas(opts); err != nil {
		return nil, err
	}
	return opts, addBudgetTextLimits(opts)
}

func buildSchemas(root string, filters []string) (object, error) {
	typeOpts, err := typeSchemas()
	if err != nil {
		return nil, err
	}
	schemas := object{}
	for name, typ := range publishedTypes() {
		schema, err := jsonschema.ForType(typ, typeOpts)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		switch name {
		case "Simulation":
			constrainSimulation(schema)
		case "UsageCost":
			constrainUsageCost(schema)
		case "UsageRecord", "UsageRecordDetail":
			constrainUsageCost(schema.Properties["cost"])
		case "UsagePage":
			constrainUsageCost(schema.Properties["records"].Items.Properties["cost"])
		}
		schema.Title = name
		// The schema describes wire shape, not semantic authorization. CEL,
		// reference resolution, quota requirements and trust remain server checks.
		schemas[name] = schema
	}
	view, err := jsonschema.For[api.AccessPointCallerView](nil)
	if err != nil {
		return nil, err
	}
	schemas["AccessPointCallerView"] = view
	schemas["AccessPointDetail"] = object{"oneOf": []any{ref("AccessPointRecord"), ref("AccessPointCallerView")}, "description": "Operators receive a full resource record; admitted nonoperators receive only the caller view. Typed record SDK methods require operator access."}
	addListPageSchemas(schemas)
	addUsageFilterSchema(schemas, filters)
	addCompositeSchemas(schemas)
	addEnterpriseCompositeSchemas(schemas)
	return schemas, nil
}

// Cost.MarshalJSON emits only basis when unknown. A cache hit worth exactly
// zero still carries a scale. Runs use null instead of an unknown cost object.
func constrainUsageCost(s *jsonschema.Schema) {
	s.Required = []string{"basis"}
	s.If = &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{
		"basis": {Const: jsonschema.Ptr[any](usageledger.BasisUnknown)},
	}}
	s.Then = &jsonschema.Schema{MaxProperties: jsonschema.Ptr(1)}
	s.Else = &jsonschema.Schema{Required: []string{"scale"}}
}

// The simulator always emits lists. A missing list must not look like a
// completed evaluation that found no routes or matching budgets.
func constrainSimulation(s *jsonschema.Schema) {
	candidates, notes := s.Properties["candidates"], s.Properties["notes"]
	backend := candidates.Items.Properties
	for _, list := range []*jsonschema.Schema{candidates, notes, backend["budget_ids"]} {
		list.Type, list.Types = "array", nil
	}
	candidates.MaxItems = jsonschema.Ptr(routing.MaxBackends)
	notes.MinItems = jsonschema.Ptr(1)
	verdicts := []any{routing.SimulationEligible, routing.SimulationBlocked, routing.SimulationUncertain}
	s.Properties["outcome"].Enum, backend["decision"].Enum = verdicts, verdicts
	s.Properties["strategy"].Enum = []any{routing.StrategyPriority, routing.StrategyWeighted, routing.StrategyLowestCost}
	backend["price_amount"].Pattern = `^(0|[1-9][0-9]*)(\.[0-9]{1,18})?$`
	backend["price_currency"].Pattern = "^[A-Z]{3}$"
	backend["breaker"].Enum = []any{routing.StateClosed, routing.StateOpen, routing.StateHalfOpen, "disabled"}
}

func buildCoreTypes() map[string]reflect.Type {
	return map[string]reflect.Type{
		"SandboxLease":       reflect.TypeFor[sandboxplex.Lease](),
		"SandboxLeaseList":   reflect.TypeFor[api.SandboxLeaseList](),
		"SandboxPolicy":      reflect.TypeFor[sandboxplex.Policy](),
		"SandboxRequest":     reflect.TypeFor[sandboxplex.Request](),
		"SimulationRequest":  reflect.TypeFor[routing.SimulationRequest](),
		"Simulation":         reflect.TypeFor[routing.Simulation](),
		"RequestExplanation": reflect.TypeFor[usageledger.Explanation](),
		"InspectionCoverage": reflect.TypeFor[hooks.CoverageCatalog](),
		"InspectionPreview":  reflect.TypeFor[hooks.Preview](),
		"AccessPoint":        reflect.TypeFor[api.AccessPoint](), "AccessPointRecord": reflect.TypeFor[record[api.AccessPoint]](),
		"AccessPointSubjects": reflect.TypeFor[api.AccessPointSubjects](), "AccessPointModel": reflect.TypeFor[api.AccessPointModel](),
		"AccessPointTool": reflect.TypeFor[api.AccessPointTool](), "AccessPointSkill": reflect.TypeFor[api.AccessPointSkill](),
		"AccessPointAgent": reflect.TypeFor[api.AccessPointAgent](), "AccessPointQoS": reflect.TypeFor[api.AccessPointQoS](),
		"AccessPointLimit": reflect.TypeFor[api.AccessPointLimit](), "RoutingBackend": reflect.TypeFor[routing.Backend](),
		"ResponseCache": reflect.TypeFor[routing.Cache](), "PolicyRule": reflect.TypeFor[toolpolicy.Rule](),
		"Budget": reflect.TypeFor[budgets.Budget](), "BudgetRecord": reflect.TypeFor[record[budgets.Budget]](),
		"BudgetStatus": reflect.TypeFor[api.BudgetStatus](), "BudgetPreview": reflect.TypeFor[api.BudgetPreview](),
		"BudgetPreviewRequest": reflect.TypeFor[api.BudgetPreviewRequest](),
		"UsageRecord":          reflect.TypeFor[usageledger.Record](), "UsagePage": reflect.TypeFor[usageledger.Page](),
		"UsageRecordDetail": reflect.TypeFor[api.UsageRecordDetail](),
		"UsageSummary":      reflect.TypeFor[usageledger.Summary](), "UsageCost": reflect.TypeFor[usageledger.Cost](),
		"UsageCounters": reflect.TypeFor[usageledger.Usage](), "APIError": reflect.TypeFor[models.APIError](),
		"CapabilityAvailability": reflect.TypeFor[modules.CapabilityAvailability](), "CapabilityList": reflect.TypeFor[modules.CapabilityList](),
		"FleetRing": reflect.TypeFor[fleet.Ring](), "FleetRingRecord": reflect.TypeFor[fleet.RingRecord](),
		"FleetRollout": reflect.TypeFor[fleet.Rollout](), "FleetRolloutRecord": reflect.TypeFor[fleet.RolloutRecord](),
		"FleetDevice": reflect.TypeFor[fleet.Device](), "FleetDeviceRecord": reflect.TypeFor[fleet.DeviceRecord](),
		"FleetDeviceDetail": reflect.TypeFor[fleet.DeviceDetail](), "FleetEnrollRequest": reflect.TypeFor[fleet.EnrollRequest](),
		"FleetDeviceUpdate": reflect.TypeFor[fleet.DeviceUpdate](), "FleetDecisionRequest": reflect.TypeFor[fleet.DecisionRequest](),
		"FleetDecisionResult": reflect.TypeFor[fleet.DecisionResult](), "FleetRolloutReport": reflect.TypeFor[fleet.RolloutReport](),
		"FleetReceipt": reflect.TypeFor[fleet.Receipt](), "FleetReceiptResult": reflect.TypeFor[fleet.ReceiptResult](),
		"AccessPolicy": reflect.TypeFor[accesspolicy.Policy](), "AccessPolicyRecord": reflect.TypeFor[record[accesspolicy.Policy]](),
		"AccessPolicyExplainRequest": reflect.TypeFor[api.AccessPolicyExplainRequest](), "AccessPolicyProjectRequest": reflect.TypeFor[api.AccessPolicyProjectRequest](),
		"AccessPolicyTestRequest": reflect.TypeFor[api.AccessPolicyTestRequest](), "AccessPolicyDecision": reflect.TypeFor[accesspolicy.Decision](),
		"AccessPolicyStackDecision": reflect.TypeFor[accesspolicy.StackDecision](), "AccessPolicyGroupProjection": reflect.TypeFor[accesspolicy.GroupProjection](),
	}
}

func addListPageSchemas(schemas object) {
	apItem := object{"oneOf": []any{ref("AccessPointRecord"), ref("AccessPointCallerView")}}
	for _, item := range []struct {
		name string
		item any
	}{
		{"AccessPoint", apItem},
		{"AccessPolicy", ref("AccessPolicyRecord")},
		{"Budget", ref("BudgetRecord")},
		{"BudgetAdjustment", ref("BudgetAdjustmentRecord")},
		{"FleetRing", ref("FleetRingRecord")},
		{"FleetRollout", ref("FleetRolloutRecord")},
		{"FleetDevice", ref("FleetDeviceRecord")},
	} {
		page := object{"type": "object", "required": []string{"records"}, "properties": object{
			"records": array(item.item), "next_cursor": object{"type": "string"}, "scanned": object{"type": "integer", "minimum": 0},
		}, "description": "Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches."}
		schemas[item.name+"Page"] = page
		schemas[item.name+"List"] = object{"oneOf": []any{array(item.item), ref(item.name + "Page")}}
	}
}

func addUsageFilterSchema(schemas object, filters []string) {
	filterProperties := object{}
	for _, name := range filters {
		filterProperties[name] = querySchema(name)
	}
	filterProperties["tags"] = object{"type": "object", "additionalProperties": object{"type": "string"}, "description": "Encode each pair as tag.<key>=<value>."}
	schemas["UsageFilter"] = object{"type": "object", "additionalProperties": false, "properties": filterProperties}
}

func buildPaths(filters []string) (object, error) {
	paths := object{}
	ids := map[string]bool{}
	for _, op := range operations {
		if ids[op.ID] {
			return nil, fmt.Errorf("duplicate operation ID %s", op.ID)
		}
		ids[op.ID] = true
		if paths[op.Path] == nil {
			paths[op.Path] = object{}
		}
		paths[op.Path].(object)[op.Method] = buildOperationEntry(op, filters)
	}
	return paths, nil
}

func buildOperationEntry(op operation, filters []string) object {
	params := buildOperationParams(op, filters)
	responses := object{
		"default": object{
			"description": "Structured refusal; no success should be inferred from an unavailable dependency.",
			"content":     object{"application/json": object{"schema": ref("APIError")}},
		},
	}
	status := "200"
	if op.Method == "delete" {
		status = "204"
	}
	if op.Success != "" {
		status = op.Success
	}
	response := object{"description": "Success"}
	if op.Response != "" {
		ct := "application/json"
		if op.ContentType != "" {
			ct = op.ContentType
		}
		response["content"] = object{ct: object{"schema": ref(op.Response)}}
	}
	if op.ETag {
		response["headers"] = object{"ETag": object{"schema": object{"type": "string"}, "description": "Quoted resource revision."}}
	}
	responses[status] = response
	if op.ID == "createBudgetTopUp" || op.ID == "createOverrideGroupTopUp" {
		// Keep 201 for clients generated from the original v1 contract.
		// The implementation returns 200 for both creation and replay.
		responses["201"] = response
		responses["200"] = object{
			"description": "Top-up saved or already present.",
			"content":     response["content"],
			"headers": object{
				"ETag":                   response["headers"].(object)["ETag"],
				"X-Aiplex-Top-Up-Status": object{"description": "An identical replay returns unchanged.", "schema": object{"type": "string"}},
			},
		}
		responses["409"] = object{
			"description": "A conflicting entry ID (TOP_UP_CONFLICT), a removed grant (TOP_UP_RETIRED), or a revision conflict. Read the current adjustment before retrying.",
			"content":     responses["default"].(object)["content"],
		}
	}
	entry := object{
		"operationId":            op.ID,
		"responses":              responses,
		"parameters":             params,
		"x-aiplex-access":        op.Access,
		"x-aiplex-tenant-scoped": !op.TenantUnscoped,
		"x-aiplex-clients":       clients(op),
	}
	if op.AllowBudgetAdjuster {
		entry["x-aiplex-budget-adjuster"] = true
	}
	if len(op.Preconditions) > 0 {
		entry["x-aiplex-preconditions"] = op.Preconditions
	}
	if op.Description != "" {
		entry["description"] = op.Description
	}
	if op.Request != "" {
		entry["requestBody"] = object{"required": true, "content": object{"application/json": object{"schema": ref(op.Request)}}}
	}
	if op.ID == "queryUsageRecords" || op.ID == "summarizeUsage" || op.ID == "exportUsage" {
		entry["x-aiplex-query-prefixes"] = []string{"tag."}
	}
	return entry
}

func buildOperationParams(op operation, filters []string) []any {
	params := extractPathParams(op.Path)
	if op.IfMatch != "" {
		params = append(params, object{
			"name":        "If-Match",
			"in":          "header",
			"required":    op.IfMatch == ifMatchRequired,
			"schema":      object{"type": "string", "pattern": "^(?:[0-9]+|\"[0-9]+\")$"},
			"description": ifMatchDescription(op),
		})
	}
	for _, hdr := range op.Headers {
		params = append(params, headerParam(hdr))
	}
	query := append([]string{}, op.Query...)
	if op.ID == "queryUsageRecords" {
		query = append(append([]string{}, filters...), "limit", "cursor")
	}
	if op.ID == "summarizeUsage" {
		query = append(append([]string{}, filters...), "group_by", "by", "bucket", "merge_sources", "feedback", "include_zero_usage_seats", "roster_id")
	}
	if op.ID == "exportUsage" {
		query = append(append([]string{}, filters...), "format", "group", "group_by", "by", "bucket", "merge_sources", "include_zero_usage_seats")
	}
	for _, name := range query {
		params = append(params, object{"name": name, "in": "query", "schema": querySchema(name)})
	}
	return params
}

func extractPathParams(path string) []any {
	matches := pathParamPattern.FindAllStringSubmatch(path, -1)
	params := make([]any, 0, len(matches))
	for _, m := range matches {
		name := m[1]
		switch name {
		case "id":
			params = append(params, object{"name": "id", "in": "path", "required": true, "schema": object{"type": "string", "minLength": 1}, "description": "One resource path segment; encode once, refuse traversal and nested path separators."})
		case "kind":
			params = append(params, object{"name": "kind", "in": "path", "required": true, "schema": object{"type": "string", "enum": []string{"agent", "user", "client"}}, "description": "Overview subject kind."})
		default:
			params = append(params, object{"name": name, "in": "path", "required": true, "schema": object{"type": "string", "minLength": 1}, "description": "One path segment; encode once and refuse traversal."})
		}
	}
	return params
}

func headerParam(name string) object {
	switch name {
	case api.InspectionViewHeader:
		return object{"name": name, "in": "header", "required": false, "schema": object{"type": "string", "enum": []string{"enforcing"}}, "description": "Omit shadow hooks and their results from this response only. By default the response includes shadow evidence."}
	case "If-Match":
		return object{"name": "If-Match", "in": "header", "required": false, "schema": object{"type": "string", "pattern": "^(?:[0-9]+|\"[0-9]+\")$"}, "description": "Optional uint64 revision (optionally quoted) for optimistic concurrency checks."}
	case "Idempotency-Key":
		return object{"name": "Idempotency-Key", "in": "header", "required": false, "schema": object{"type": "string", "minLength": 1}, "description": "Caller idempotency key so retries do not duplicate run mutations."}
	case "X-Request-Id", "X-Client-Request-Id":
		return object{"name": name, "in": "header", "required": false, "schema": object{"type": "string", "minLength": 1}, "description": "Caller-supplied request correlation identifier (UUID generated by SDK when omitted)."}
	case "X-AIPlex-Tags":
		return object{"name": name, "in": "header", "required": false, "schema": object{"type": "string"}, "description": "Comma-separated key=value workflow attribution tags."}
	default:
		return object{"name": name, "in": "header", "required": false, "schema": object{"type": "string"}}
	}
}

// clients names the languages that have a convenience method for op. A
// language without one is omitted, not empty: its users reach the operation
// through the shared transport.
func clients(op operation) object {
	out := object{}
	for _, c := range [][2]string{{"go", op.Go}, {"python", op.Python}, {"typescript", op.TypeScript}} {
		if c[1] != "" {
			out[c[0]] = c[1]
		}
	}
	return out
}

// ifMatchDescription words the header for the operation's declared semantics.
// The first form is the text every access point and budget write has always
// carried.
func ifMatchDescription(op operation) string {
	if op.IfMatch == ifMatchCreateOrReplace && op.Method == "post" {
		return "Optional uint64 revision (optionally quoted) of the current adjustment record for optimistic concurrency checks; stale values return 409."
	}
	if (op.IfMatch == ifMatchCreateOrReplace && op.Method == "put") || (op.IfMatch == ifMatchRequired && op.Method == "delete") {
		return "Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409."
	}
	return "Exact uint64 revision (optionally quoted) of the current record. Required and positive: a missing or 0 value is 428 REVISION_REQUIRED, and a stale value is 409 REVISION_CONFLICT."
}

func querySchema(name string) object {
	switch name {
	case "limit":
		return object{"type": "integer", "minimum": 1, "maximum": 1000, "default": 100}
	case "offset":
		return object{"type": "integer", "minimum": 0}
	case "from_seq":
		return object{"type": "integer", "format": "int64", "minimum": 1}
	case "status_code":
		return object{"type": "integer", "minimum": 100, "maximum": 599}
	case "batch", "merge_sources", "feedback", "has_unknown_effects", "has_obligations", "include_unadmitted", "include_reported", "include_top_spenders", "include_zero_usage_seats", "active", "verbose":
		return object{"type": "boolean"}
	case "format":
		return object{"type": "string", "enum": []string{"csv", "jsonl"}}
	case "kind":
		return object{"type": "string", "enum": []string{"agent", "user", "client"}}
	case "request_id", "client_request_id", "parent_request_id", "trace_id":
		return object{"type": "string", "minLength": 1}
	default:
		return object{"type": "string"}
	}
}

func usageFilters(root string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "internal/api/usage.go"), nil, 0)
	if err != nil {
		return nil, err
	}
	var found []string
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range v.Names {
			if name.Name != "usageFilterParams" {
				continue
			}
			if i >= len(v.Values) {
				continue
			}
			lit, ok := v.Values[i].(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, elt := range lit.Elts {
				b, ok := elt.(*ast.BasicLit)
				if !ok {
					continue
				}
				value, e := strconv.Unquote(b.Value)
				if e == nil {
					found = append(found, value)
				}
			}
		}
		return true
	})
	if len(found) == 0 {
		return nil, fmt.Errorf("usageFilterParams not found; update the contract emitter for changed parser shape")
	}
	sort.Strings(found)
	return found, nil
}

// addDerivedDecimalSchemas describes the cost types whose MarshalJSON adds
// amount_decimal and, where there is a gross amount, gross_amount_decimal.
// Reflection sees only the struct fields, so without this the published schema
// would reject real responses.
func addDerivedDecimalSchemas(opts *jsonschema.ForOptions) error {
	for _, typ := range []reflect.Type{reflect.TypeFor[usageledger.Cost](), reflect.TypeFor[usageledger.CostTotal](), reflect.TypeFor[api.OverviewCost]()} {
		schema, err := jsonschema.ForType(typ, opts)
		if err != nil {
			return fmt.Errorf("%s: %w", typ, err)
		}
		schema.Properties["amount_decimal"] = &jsonschema.Schema{Type: "string", Description: "amount as an exact decimal at scale (derived; amount and scale are authoritative)."}
		if schema.Properties["gross_amount"] != nil {
			schema.Properties["gross_amount_decimal"] = &jsonschema.Schema{Type: "string", Description: "gross_amount as an exact decimal at scale (derived)."}
		}
		opts.TypeSchemas[typ] = schema
	}
	return nil
}

// addBudgetTextLimits publishes the limits budgets.Budget.ValidateText holds
// the budget's texts to. maxLength counts code points, as the server does. The
// v1 contract states none for display_name, and a constraint added later would
// break it (tools/v1compat), so that limit is a description only.
func addBudgetTextLimits(opts *jsonschema.ForOptions) error {
	typ := reflect.TypeFor[budgets.Budget]()
	schema, err := jsonschema.ForType(typ, opts)
	if err != nil {
		return fmt.Errorf("%s: %w", typ, err)
	}
	schema.Properties["display_name"].Description = fmt.Sprintf("At most %d characters.", budgets.MaxDisplayNameLength)
	schema.Properties["refusal_message"].MaxLength = jsonschema.Ptr(budgets.MaxRefusalMessageLength)
	opts.TypeSchemas[typ] = schema
	return nil
}
