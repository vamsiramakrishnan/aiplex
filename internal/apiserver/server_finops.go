package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func bigQuerySinkEnabled(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	return strings.TrimSpace(cfg.BigQueryProject) != "" ||
		strings.TrimSpace(cfg.BigQueryDataset) != "" ||
		strings.TrimSpace(cfg.BigQueryTable) != "" ||
		strings.TrimSpace(cfg.BigQueryEndpoint) != ""
}

func wrapUsageLedgerBigQuery(ctx context.Context, ledger usageledger.Store, cfg *config.Config, closers *[]func()) (usageledger.Store, error) {
	if !bigQuerySinkEnabled(cfg) {
		return ledger, nil
	}
	sink, err := usageledger.NewBigQuerySink(ctx, usageledger.BigQuerySinkConfig{
		Enabled:          true,
		ProjectID:        strings.TrimSpace(cfg.BigQueryProject),
		DatasetID:        strings.TrimSpace(cfg.BigQueryDataset),
		TableID:          strings.TrimSpace(cfg.BigQueryTable),
		EndpointOverride: strings.TrimSpace(cfg.BigQueryEndpoint),
		QueueCapacity:    cfg.BigQueryQueueSize,
		BatchSize:        cfg.BigQueryBatchSize,
		FlushInterval:    cfg.BigQueryFlushInterval,
		RequestTimeout:   cfg.BigQueryRequestTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("bigquery usage sink configuration failed: %w", err)
	}
	if closers != nil && sink != nil {
		// Appended BEFORE recorder.Flush so LIFO runs recorder.Flush first and then drains sink.
		*closers = append(*closers, func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := sink.Close(stopCtx); err != nil {
				log.Error().Err(err).Msg("bigquery usage sink shutdown flush failed")
			}
		})
	}
	return usageledger.NewBigQueryTeeStore(ledger, sink), nil
}

func registerRecorderFlushCloser(recorder *usageledger.Recorder, closers *[]func()) {
	if recorder == nil || closers == nil {
		return
	}
	*closers = append(*closers, func() {
		recorder.Flush()
	})
}

func effectiveSelfServiceTopUpURL(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if u := strings.TrimSpace(cfg.SelfServiceTopUpURL); u != "" {
		return u
	}
	if pub := strings.TrimSpace(cfg.PublicURL); pub != "" {
		return strings.TrimRight(pub, "/") + "/me/budgets"
	}
	return ""
}

func parseTopUpSurveyQuestions(raw string) ([]budgets.TopUpSurveyQuestion, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var qs []budgets.TopUpSurveyQuestion
	dec := json.NewDecoder(bytes.NewReader([]byte(trimmed)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&qs); err != nil {
		return nil, fmt.Errorf("parse top-up survey questions: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("trailing tokens in top-up survey questions")
	}
	if err := budgets.ValidateSurveyQuestions(qs); err != nil {
		return nil, fmt.Errorf("validate top-up survey questions: %w", err)
	}
	return qs, nil
}

func attachQuotaFinOpsConfig(cfg *config.Config, st serverStorage, connectedH *api.ConnectedHandler, usageH *api.UsageHandler) {
	if connectedH != nil && connectedH.Quota != nil {
		connectedH.Quota.SetContractDiscountsStore(st.resources)
		connectedH.Quota.SetSelfServiceTopUpURL(st.resources, effectiveSelfServiceTopUpURL(cfg))
		if usageH != nil {
			usageH.Quota = connectedH.Quota
		}
	}
}

func buildMeAndTopUpHandlers(in handlerBundleInput) (*api.MeHandler, *api.TopUpRequestsHandler, error) {
	surveyQuestions, err := parseTopUpSurveyQuestions(in.cfg.TopUpSurveyQuestionsJSON)
	if err != nil {
		return nil, nil, err
	}
	topUpStore := budgets.NewTopUpRequestStore(in.st.resources)
	meH := api.NewMeHandler(api.MeHandlerConfig{
		Connected:       in.connectedH,
		Store:           in.st.resources,
		TopUpStore:      topUpStore,
		Ledger:          in.usageH.Ledger,
		WriteLoss:       in.usageH.WriteLoss,
		Tenant:          in.connectedH.Tenant,
		Alerts:          in.connectedH.Alerts,
		SurveyQuestions: surveyQuestions,
		ApproverGroups:  in.cfg.TopUpApproverGroups,
		DefaultTopUpURL: effectiveSelfServiceTopUpURL(in.cfg),
		Development:     in.cfg.DevelopmentMode,
	})
	topUpH := api.NewTopUpRequestsHandler(api.TopUpRequestsConfig{
		Connected:   in.connectedH,
		TopUpStore:  topUpStore,
		Store:       in.st.resources,
		Tenant:      in.connectedH.Tenant,
		Audit:       in.st.audit,
		Signer:      in.auditSigner,
		Alerts:      in.connectedH.Alerts,
		Development: in.cfg.DevelopmentMode,
	})
	return meH, topUpH, nil
}

func buildServerHandlersChecked(in handlerBundleInput) (serverHandlers, error) {
	meH, topUpH, err := buildMeAndTopUpHandlers(in)
	if err != nil {
		return serverHandlers{}, err
	}
	h := buildHandlerBundle(in)
	h.meH = meH
	h.topUpH = topUpH
	return h, nil
}
