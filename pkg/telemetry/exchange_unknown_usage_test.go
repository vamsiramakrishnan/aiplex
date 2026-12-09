package telemetry

import (
	"context"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestUnknownUsageRestrictedToTokenBearingPlanesAndKnownCheck(t *testing.T) {
	t.Run("mcp_and_skills_without_usage_do_not_increment_unknown_usage", func(t *testing.T) {
		tel := setup(t, nil)
		Metrics().RecordExchange(context.Background(), Exchange{
			Plane:     usageledger.PlaneMCP,
			MCPMethod: "tools/call",
			ToolName:  "echo",
			Status:    usageledger.StatusOK,
			Cost:      usageledger.UnknownCost(),
		})
		Metrics().RecordExchange(context.Background(), Exchange{
			Plane:         usageledger.PlaneSkills,
			OperationName: OpInvokeSkill,
			SkillName:     "code-review",
			Status:        usageledger.StatusOK,
			Cost:          usageledger.UnknownCost(),
		})
		text := prometheusText(t, tel)
		if strings.Contains(text, "aiplex_usage_unknown_usage_total") {
			t.Fatalf("unexpected unknown_usage metric for MCP/Skills exchanges:\n%s", text)
		}
	})

	t.Run("empty_non_nil_usage_on_llm_and_a2a_counts_as_unknown", func(t *testing.T) {
		tel := setup(t, nil)
		Metrics().RecordExchange(context.Background(), Exchange{
			Plane:         usageledger.PlaneLLM,
			OperationName: OpChat,
			RequestModel:  "gpt-4o",
			Status:        usageledger.StatusOK,
			Usage:         &usageledger.Usage{},
			Cost:          usageledger.UnknownCost(),
		})
		Metrics().RecordExchange(context.Background(), Exchange{
			Plane:         usageledger.PlaneA2A,
			OperationName: OpInvokeAgent,
			ResourceID:    "agent-empty-usage",
			Status:        usageledger.StatusOK,
			Usage:         &usageledger.Usage{},
			Cost:          usageledger.UnknownCost(),
		})
		text := prometheusText(t, tel)
		var found []string
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "aiplex_usage_unknown_usage_total{") {
				found = append(found, line)
			}
		}
		if len(found) != 2 {
			t.Fatalf("expected 2 unknown_usage series (llmplex and a2aplex), got %d (%v)\n%s", len(found), found, text)
		}
		for _, line := range found {
			if !strings.Contains(line, `aiplex_usage_bound="unknown"`) || !strings.HasSuffix(line, "} 1") {
				t.Fatalf("unexpected unknown_usage sample: %q", line)
			}
		}
	})
}
