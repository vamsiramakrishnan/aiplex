package api

import (
	"context"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// reportedUsageLedger mirrors POST /api/v1/llm/usage reports into the usage
// ledger with source=reported. The legacy report stays authoritative for that
// endpoint's response; mirroring failures are logged only.
type reportedUsageLedger struct {
	recorder *usageledger.Recorder
	tenant   TenantResolver
	prices   func(context.Context, string) ([]usageledger.Price, error)
}

// WithUsageLedger mirrors reported usage into the ledger. Configure before
// serving. prices may be nil, in which case reported cost is unknown.
func (h *LLMHandler) WithUsageLedger(recorder *usageledger.Recorder, tenant TenantResolver, prices func(context.Context, string) ([]usageledger.Price, error)) *LLMHandler {
	h.ledger = reportedUsageLedger{recorder: recorder, tenant: tenant, prices: prices}
	return h
}

// reportedRecord maps a legacy report. The report's float cost is not copied:
// it is not a fixed-point amount, so cost is estimated from a model-price
// resource or left unknown.
func copyInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	return usageledger.Int64(*v)
}

func reportedRecord(tenant, requestID string, report models.UsageRecord) usageledger.Record {
	finished := report.Timestamp.UTC()
	latency := int64(report.LatencyMs)
	if latency < 0 {
		latency = 0
	}
	started := finished.Add(-time.Duration(latency) * time.Millisecond)
	inTok := copyInt64Ptr(report.InputTokens)
	outTok := copyInt64Ptr(report.OutputTokens)
	totTok := copyInt64Ptr(report.TotalTokens)
	var usage *usageledger.Usage
	if inTok != nil || outTok != nil || totTok != nil {
		usage = &usageledger.Usage{
			InputTokens:  inTok,
			OutputTokens: outTok,
			TotalTokens:  totTok,
		}
	}
	var attrs map[string]string
	addAttr := func(k, v string) {
		if v == "" {
			return
		}
		if len(v) > usageledger.MaxLabelValueLength {
			v = truncateUTF8Bytes(v, usageledger.MaxLabelValueLength)
		}
		if attrs == nil {
			attrs = map[string]string{}
		}
		attrs[k] = v
	}
	addAttr("user_id", report.UserID)
	addAttr("agent_id", report.AgentID)
	return usageledger.Record{
		ID: usageledger.NewID(), TenantID: tenant, StartedAt: started, FinishedAt: finished, LatencyMS: latency,
		Plane: usageledger.PlaneLLM, Provider: report.Provider, ModelID: report.ModelID,
		RequestID: requestID, ReportedAttributes: attrs,
		Status: usageledger.StatusOK, Source: usageledger.SourceReported, Requests: 1,
		Usage: usage,
		Cost:  usageledger.UnknownCost(),
	}
}

func (l reportedUsageLedger) record(r *http.Request, report models.UsageRecord) {
	if l.recorder == nil || l.tenant == nil {
		return
	}
	tenant, err := l.tenant(r)
	if err != nil || tenant == "" {
		log.Warn().Str("request_id", GetRequestID(r.Context())).Msg("reported usage not mirrored to ledger: no verified tenant")
		return
	}
	record := reportedRecord(tenant, GetRequestID(r.Context()), report)
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		record.PrincipalID = identity.PrincipalID
		record.PrincipalDisplay = principalDisplay(identity)
		record.ActorID = identity.ActorID
		record.ActorDisplay = boundedDisplay(identity.ActorSubject)
		record.ClientID = identity.AuthorizedParty
	}
	// A reported record is correlated with the request that reported it.
	record.TraceID, record.SpanID = telemetry.TraceID(r.Context()), telemetry.SpanID(r.Context())
	prices := l.prices
	l.recorder.Submit(r.Context(), func(ctx context.Context) (usageledger.Record, error) {
		if prices != nil {
			if list, err := prices(ctx, tenant); err == nil {
				record.Cost = usageledger.Estimate(list, record)
			}
		}
		return record, nil
	})
}

func truncateUTF8Bytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
