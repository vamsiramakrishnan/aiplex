//go:build shadowcompat

// This program is built separately against each unmodified release's module.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	sdk "github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func main() {
	var cfg struct {
		URL       string `json:"url"`
		RecordID  string `json:"record_id"`
		RequestID string `json:"request_id"`
	}
	raw, err := os.ReadFile(os.Args[1])
	check(err)
	check(json.Unmarshal(raw, &cfg))
	c := sdk.NewClient(cfg.URL)
	ctx := context.Background()
	if len(os.Args) > 2 && os.Args[2] == "--rewrite-shadow" {
		policy, err := c.GetHookPolicy(ctx, "compat-shadow")
		check(err)
		policy.Policy.Description = "edited by a released SDK"
		_, err = c.PutHookPolicy(ctx, policy.Policy, policy.Revision)
		if err != nil {
			fmt.Printf("policy update refused: %v\n", err)
		} else {
			fmt.Println("policy update accepted")
		}
		return
	}
	preview, err := c.PreviewInspection(ctx, sdk.InspectionTarget{Surface: "surface"})
	check(err)
	if len(preview.Hooks) != 1 {
		panic("enforcing preview changed")
	}
	r, err := c.GetUsageLedgerRecord(ctx, cfg.RecordID)
	check(err)
	if r.ID != cfg.RecordID || r.Cost.Amount != "14" || r.Cost.Scale != 6 || r.Cost.Currency != "USD" || r.Cost.Basis != "settled" || r.Usage == nil || r.Usage.CacheWriteTokens != nil || *r.Usage.InputTokens != 3 || *r.Usage.CacheReadTokens != 1 || *r.Usage.OutputTokens != 2 || *r.Usage.ReasoningTokens != 1 || *r.Usage.TotalTokens != 6 {
		panic("accounting changed")
	}
	if r.Hooks == nil || r.Hooks.Decision != "transform" || r.Hooks.Withheld() || r.Hooks.FailOpenUsed {
		panic("enforcement changed")
	}
	page, err := c.QueryUsageRecords(ctx, sdk.UsageRecordsQuery{})
	check(err)
	found := false
	for _, item := range page.Records {
		found = found || item.ID == r.ID
	}
	if !found {
		panic("record missing from list")
	}
	explanation, err := c.ExplainRequest(ctx, cfg.RequestID)
	check(err)
	if len(explanation.Exchanges) == 0 {
		panic("missing explanation")
	}
	accepted := int64(1)
	productivity, err := c.RecordUsageProductivity(ctx, sdk.ProductivityReportRequest{Harness: "codex", WorkflowLoop: "outer_loop", ToolCallsAccepted: &accepted})
	check(err)
	if productivity.Source != "reported" || productivity.Hooks != nil || productivity.Cost.Basis != "unknown" {
		panic("productivity changed")
	}
	fmt.Println("Go: five public SDK operations passed; accounting and enforcement preserved")
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}
