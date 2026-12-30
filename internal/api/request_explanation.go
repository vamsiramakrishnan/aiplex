package api

import (
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Bound both response size and storage work, including empty continuation pages.
const maxExplainReads = 64
const maxExplainExchanges = 128

func (h *UsageHandler) ExplainRequest(w http.ResponseWriter, r *http.Request) {
	tenant, visibility, masked, ok := h.finopsScope(w, r)
	if !ok {
		return
	}
	root := idParam(r)
	if !requestIDPattern.MatchString(root) || r.URL.RawQuery != "" {
		usageQueryError(w, r, "expected one valid request ID and no query parameters")
		return
	}
	enforcingOnly := enforcingView(w, r)
	out := usageledger.Explanation{RequestID: root, Exchanges: []usageledger.ExchangeEvidence{}}
	// Look up the root and then walk children breadth-first. Store filters apply
	// to every edge; correlation can never widen the caller's visibility.
	queue := []usageledger.Filter{{RequestID: root}, {ParentRequestID: root}}
	visited := map[string]bool{root: true}
	seen := map[string]bool{}
	for reads := 0; len(queue) != 0; {
		f := queue[0]
		queue = queue[1:]
		f.Visibility, f.Source = visibility, usageledger.SourceManaged
		cursor := ""
		for {
			if reads == maxExplainReads || len(out.Exchanges) == maxExplainExchanges {
				out.Truncated = true
				break
			}
			reads++
			page, err := h.Ledger.List(r.Context(), tenant, usageledger.Query{Filter: f, Limit: maxExplainExchanges - len(out.Exchanges), Cursor: cursor})
			if err != nil {
				h.storeError(w, r, err)
				return
			}
			for _, rec := range page.Records {
				if rec.TenantID != tenant || !f.Matches(rec) || seen[rec.ID] {
					continue
				}
				seen[rec.ID] = true
				if masked {
					rec = rec.Clone()
					h.maskRecord(tenant, &rec)
				} else if visibility != nil {
					rec = rec.Clone()
					rec.RedactRouting()
				}
				entry := usageledger.ExchangeFacts(rec)
				if enforcingOnly {
					entry.Inspection = enforcingHooks(entry.Inspection)
				}
				if entry.AttemptID != "" && h.VisibleQuotaState != nil {
					entry.QuotaState = h.VisibleQuotaState(r, tenant, entry.AttemptID)
				}
				out.Exchanges = append(out.Exchanges, entry)
				if rec.RequestID != "" && !visited[rec.RequestID] {
					visited[rec.RequestID] = true
					queue = append(queue, usageledger.Filter{ParentRequestID: rec.RequestID})
				}
			}
			if page.NextCursor == "" {
				break
			}
			if page.NextCursor == cursor {
				out.Truncated = true
				break
			}
			cursor = page.NextCursor
		}
		if out.Truncated {
			break
		}
	}
	h.populateExplanationAttestations(r, tenant, visibility, &out)
	if masked {
		for i := range out.Attestations {
			att := out.Attestations[i].Clone()
			att.PrincipalID = h.pseudonymizeID(tenant, att.PrincipalID)
			att.ActorID = h.pseudonymizeID(tenant, att.ActorID)
			out.Attestations[i] = att
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, out)
}
