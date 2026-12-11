package main

import (
	"reflect"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type productivityReportRequest struct {
	Plane             string                           `json:"plane,omitempty"`
	Provider          string                           `json:"provider,omitempty"`
	ModelID           string                           `json:"model_id,omitempty"`
	AccessPointID     string                           `json:"access_point_id,omitempty"`
	RequestID         string                           `json:"request_id,omitempty"`
	ParentRequestID   string                           `json:"parent_request_id,omitempty"`
	ClientRequestID   string                           `json:"client_request_id,omitempty"`
	TraceID           string                           `json:"trace_id,omitempty"`
	SessionID         string                           `json:"session_id,omitempty"`
	Harness           string                           `json:"harness,omitempty"`
	HarnessVersion    string                           `json:"harness_version,omitempty"`
	WorkflowLoop      string                           `json:"workflow_loop,omitempty"`
	StartedAt         *time.Time                       `json:"started_at,omitempty"`
	FinishedAt        *time.Time                       `json:"finished_at,omitempty"`
	Productivity      *usageledger.ProductivityMetrics `json:"productivity,omitempty"`
	ToolCallsAccepted *int64                           `json:"tool_calls_accepted,omitempty"`
	ToolCallsModified *int64                           `json:"tool_calls_modified,omitempty"`
	ToolCallsRejected *int64                           `json:"tool_calls_rejected,omitempty"`
	PRCorrelationID   string                           `json:"pr_correlation_id,omitempty"`
	PRState           string                           `json:"pr_state,omitempty"`
}

type bulkLicensedSeatsRequest struct {
	Seats []usageledger.LicensedSeat `json:"seats"`
}

type bulkLicensedSeatRowError struct {
	Index  int    `json:"index"`
	SeatID string `json:"seat_id,omitempty"`
	Error  string `json:"error"`
}

type bulkLicensedSeatsResponse struct {
	Total   int                        `json:"total"`
	Created int                        `json:"created"`
	Updated int                        `json:"updated"`
	Failed  int                        `json:"failed"`
	Errors  []bulkLicensedSeatRowError `json:"errors,omitempty"`
}

func addEnterpriseTypes(types map[string]reflect.Type) {
	types["BulkAdjustmentRequest"] = reflect.TypeFor[api.BulkAdjustmentRequest]()
	types["BulkAdjustmentResponse"] = reflect.TypeFor[api.BulkAdjustmentResponse]()
	types["MeBudgetsResponse"] = reflect.TypeFor[api.MeBudgetsResponse]()
	types["MeUsageResponse"] = reflect.TypeFor[api.MeUsageResponse]()
	types["CreateTopUpRequestBody"] = reflect.TypeFor[api.CreateTopUpRequestBody]()
	types["DecideTopUpRequestBody"] = reflect.TypeFor[api.DecideTopUpRequestBody]()
	types["TopUpRequest"] = reflect.TypeFor[budgets.TopUpRequest]()
	types["ProductivityReportRequest"] = reflect.TypeFor[productivityReportRequest]()
	types["ContractDiscount"] = reflect.TypeFor[pricecatalog.ContractDiscount]()
	types["ContractDiscountRecord"] = reflect.TypeFor[record[pricecatalog.ContractDiscount]]()
	types["LicensedSeat"] = reflect.TypeFor[usageledger.LicensedSeat]()
	types["LicensedSeatRecord"] = reflect.TypeFor[record[usageledger.LicensedSeat]]()
	types["BulkLicensedSeatsRequest"] = reflect.TypeFor[bulkLicensedSeatsRequest]()
	types["BulkLicensedSeatsResponse"] = reflect.TypeFor[bulkLicensedSeatsResponse]()
}

func addEnterpriseCompositeSchemas(schemas object) {
	schemas["TopUpRequestList"] = object{
		"type":       "object",
		"required":   []string{"top_up_requests"},
		"properties": object{"top_up_requests": array(ref("TopUpRequest"))},
	}
	schemas["UsageExportOutput"] = object{
		"type":        "string",
		"description": "CSV (text/csv) or JSONL (application/x-ndjson) stream depending on the format query parameter.",
	}
	schemas["ContractDiscountList"] = array(ref("ContractDiscountRecord"))
	schemas["LicensedSeatList"] = array(ref("LicensedSeatRecord"))
}

func modelCapabilitiesSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"input_token_limit":  {Type: "integer", Format: "int64"},
			"output_token_limit": {Type: "integer", Format: "int64"},
			"thinking_supported": {Type: "boolean"},
			"default_tier":       {Type: "string"},
		},
	}
}
