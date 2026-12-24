package sqlstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	kindInstance    = "instance"
	kindTemplate    = "template"
	kindAgent       = "agent"
	kindUserScopes  = "user_scopes"
	kindRoute       = "route_config"
	kindProvider    = "provider_config"
	kindRoleBinding = "role_binding"
	kindDelegation  = "delegation"

	evHistory     = "deploy_history"
	evLegacyUsage = "legacy_usage"
	evSkillInv    = "skill_invocation"
	evPolicyDeny  = "policy_denial"
	evQuarantine  = "quarantined_exec"
	evOpAudit     = "operator_audit"
)

// --- helpers ----------------------------------------------------------------

func (s *Store) putEntity(ctx context.Context, kind, id, groupKey string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO legacy_entities (kind, id, group_key, payload_json, updated_at_ns) VALUES (?, ?, ?, ?, ?) ON CONFLICT (kind, id) DO UPDATE SET group_key = excluded.group_key, payload_json = excluded.payload_json, updated_at_ns = excluded.updated_at_ns`),
			kind, id, groupKey, string(raw), time.Now().UTC().UnixNano(),
		)
		return err
	})
}

func (s *Store) getEntity(ctx context.Context, kind, id string, out any) error {
	var raw string
	err := s.db.QueryRowContext(
		ctx,
		s.rebind(`SELECT payload_json FROM legacy_entities WHERE kind = ? AND id = ?`),
		kind, id,
	).Scan(&raw)
	if scanErrNotFound(err) || isUnstorableText(err) {
		return registry.ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), out)
}

func (s *Store) deleteEntity(ctx context.Context, kind, id string) error {
	return s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM legacy_entities WHERE kind = ? AND id = ?`), kind, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return registry.ErrNotFound
		}
		return nil
	})
}

func (s *Store) listEntitiesRaw(ctx context.Context, kind, groupKey string) ([]string, error) {
	var rows *sql.Rows
	var err error
	if groupKey == "" {
		rows, err = s.db.QueryContext(ctx, s.rebind(`SELECT payload_json FROM legacy_entities WHERE kind = ? ORDER BY id ASC`), kind)
	} else {
		rows, err = s.db.QueryContext(ctx, s.rebind(`SELECT payload_json FROM legacy_entities WHERE kind = ? AND group_key = ? ORDER BY id ASC`), kind, groupKey)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

func randomEventID(kind string, now time.Time) (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s_%d_%s", kind, now.UTC().UnixNano(), hex.EncodeToString(b[:])), nil
}

func (s *Store) appendEvent(ctx context.Context, kind, id, scopeKey, secondaryKey string, ts time.Time, v any) error {
	return s.insertEvent(ctx, kind, id, scopeKey, secondaryKey, ts, v, false)
}

func (s *Store) insertEvent(ctx context.Context, kind, id, scopeKey, secondaryKey string, ts time.Time, v any, failOnConflict bool) error {
	now := time.Now().UTC()
	if id == "" {
		generated, err := randomEventID(kind, now)
		if err != nil {
			return err
		}
		id = generated
	}
	if ts.IsZero() {
		ts = now
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO legacy_events (kind, id, scope_key, secondary_key, timestamp_ns, payload_json) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (kind, id) DO NOTHING`),
			kind, id, scopeKey, secondaryKey, ts.UTC().UnixNano(), string(raw),
		)
		if err != nil {
			return err
		}
		if failOnConflict {
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				return registry.ErrAlreadyExists
			}
		}
		return nil
	})
}

func (s *Store) listEventsRaw(ctx context.Context, kind, scopeKey, secondaryKey string, since time.Time, limit int) ([]string, error) {
	var where []string
	var args []any
	where = append(where, "kind = ?")
	args = append(args, kind)
	if scopeKey != "" {
		where = append(where, "scope_key = ?")
		args = append(args, scopeKey)
	}
	if secondaryKey != "" {
		where = append(where, "secondary_key = ?")
		args = append(args, secondaryKey)
	}
	if !since.IsZero() {
		where = append(where, "timestamp_ns >= ?")
		args = append(args, since.UTC().UnixNano())
	}
	q := `SELECT payload_json FROM legacy_events WHERE ` + strings.Join(where, " AND ") + ` ORDER BY timestamp_ns DESC, id DESC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

// --- Instances --------------------------------------------------------------

func (s *Store) GetInstance(ctx context.Context, id string) (*models.Instance, error) {
	var inst models.Instance
	if err := s.getEntity(ctx, kindInstance, id, &inst); err != nil {
		return nil, err
	}
	return &inst, nil
}

func (s *Store) ListInstances(ctx context.Context, plane models.Plane) ([]models.Instance, error) {
	raws, err := s.listEntitiesRaw(ctx, kindInstance, string(plane))
	if err != nil {
		return nil, err
	}
	out := make([]models.Instance, 0, len(raws))
	for _, r := range raws {
		var inst models.Instance
		if err := json.Unmarshal([]byte(r), &inst); err != nil {
			return nil, err
		}
		out = append(out, inst)
	}
	return out, nil
}

func (s *Store) PutInstance(ctx context.Context, inst *models.Instance) error {
	return s.putEntity(ctx, kindInstance, inst.ID, string(inst.Plane), inst)
}

func (s *Store) DeleteInstance(ctx context.Context, id string) error {
	return s.deleteEntity(ctx, kindInstance, id)
}

func (s *Store) CountInstancesWithRuntime(ctx context.Context, engine models.RuntimeEngine) (int, error) {
	list, err := s.ListInstances(ctx, "")
	if err != nil {
		return 0, err
	}
	count := 0
	for _, inst := range list {
		if inst.Runtime.Engine == engine {
			count++
		}
	}
	return count, nil
}

// --- Templates --------------------------------------------------------------

func (s *Store) GetTemplate(ctx context.Context, id string) (*models.Template, error) {
	var tmpl models.Template
	if err := s.getEntity(ctx, kindTemplate, id, &tmpl); err != nil {
		return nil, err
	}
	tmpl.NormalizePricing()
	return &tmpl, nil
}

func (s *Store) ListTemplates(ctx context.Context, plane models.Plane, page, pageSize int) ([]models.Template, int, error) {
	raws, err := s.listEntitiesRaw(ctx, kindTemplate, string(plane))
	if err != nil {
		return nil, 0, err
	}
	all := make([]models.Template, 0, len(raws))
	for _, r := range raws {
		var tmpl models.Template
		if err := json.Unmarshal([]byte(r), &tmpl); err != nil {
			return nil, 0, err
		}
		tmpl.NormalizePricing()
		all = append(all, tmpl)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Name != all[j].Name {
			return all[i].Name < all[j].Name
		}
		return all[i].ID < all[j].ID
	})
	total := len(all)
	if page < 0 {
		page = 0
	}
	if pageSize <= 0 {
		pageSize = 50
	}
	if page > total/pageSize {
		return []models.Template{}, total, nil
	}
	start := page * pageSize
	if start >= total {
		return []models.Template{}, total, nil
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return all[start:end], total, nil
}

func (s *Store) PutTemplate(ctx context.Context, t *models.Template) error {
	return s.putEntity(ctx, kindTemplate, t.ID, string(t.Plane), t)
}

// --- Agents -----------------------------------------------------------------

func (s *Store) GetAgent(ctx context.Context, clientID string) (*models.Agent, error) {
	var a models.Agent
	if err := s.getEntity(ctx, kindAgent, clientID, &a); err != nil {
		return nil, err
	}
	a.ClientSecret = ""
	return &a, nil
}

func (s *Store) ListAgents(ctx context.Context) ([]models.Agent, error) {
	raws, err := s.listEntitiesRaw(ctx, kindAgent, "")
	if err != nil {
		return nil, err
	}
	out := make([]models.Agent, 0, len(raws))
	for _, r := range raws {
		var a models.Agent
		if err := json.Unmarshal([]byte(r), &a); err != nil {
			return nil, err
		}
		a.ClientSecret = ""
		out = append(out, a)
	}
	return out, nil
}

func (s *Store) PutAgent(ctx context.Context, a *models.Agent) error {
	cp := *a
	cp.ClientSecret = ""
	_, err := s.putVersionedUnconditional(ctx, registry.ConfigAgent, cp.ClientID, &cp)
	return err
}

func (s *Store) DeleteAgent(ctx context.Context, clientID string) error {
	return s.deleteVersionedUnconditional(ctx, registry.ConfigAgent, clientID)
}

// --- Deploy History ---------------------------------------------------------

func (s *Store) AppendHistory(ctx context.Context, h *models.DeployHistory) error {
	return s.appendEvent(ctx, evHistory, h.ID, h.InstanceID, "", h.Timestamp, h)
}

func (s *Store) ListHistory(ctx context.Context, instanceID string, limit int) ([]models.DeployHistory, error) {
	raws, err := s.listEventsRaw(ctx, evHistory, instanceID, "", time.Time{}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]models.DeployHistory, 0, len(raws))
	for _, r := range raws {
		var h models.DeployHistory
		if err := json.Unmarshal([]byte(r), &h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

// --- User Scopes ------------------------------------------------------------

type sqlUserScopes struct {
	Scopes   []string `json:"scopes"`
	Revision int64    `json:"revision"`
}

func (s *Store) GetUserScopes(ctx context.Context, userID string) ([]string, error) {
	var rec sqlUserScopes
	err := s.getEntity(ctx, kindUserScopes, userID, &rec)
	if err == registry.ErrNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return append([]string(nil), rec.Scopes...), nil
}

func (s *Store) SetUserScopes(ctx context.Context, userID string, scopes []string) error {
	rec := sqlUserScopes{Scopes: append([]string(nil), scopes...)}
	_, err := s.putVersionedUnconditional(ctx, registry.ConfigUserScopes, userID, &rec)
	return err
}

// --- LLM Routes & Providers -------------------------------------------------

func (s *Store) GetRouteConfig(ctx context.Context, modelID string) (*models.LLMRouteConfig, error) {
	var rc models.LLMRouteConfig
	if err := s.getEntity(ctx, kindRoute, modelID, &rc); err != nil {
		return nil, err
	}
	return &rc, nil
}

func (s *Store) ListRouteConfigs(ctx context.Context) ([]models.LLMRouteConfig, error) {
	raws, err := s.listEntitiesRaw(ctx, kindRoute, "")
	if err != nil {
		return nil, err
	}
	out := make([]models.LLMRouteConfig, 0, len(raws))
	for _, r := range raws {
		var rc models.LLMRouteConfig
		if err := json.Unmarshal([]byte(r), &rc); err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, nil
}

func (s *Store) PutRouteConfig(ctx context.Context, rc *models.LLMRouteConfig) error {
	cp := *rc
	_, err := s.putVersionedUnconditional(ctx, registry.ConfigRoute, cp.ModelID, &cp)
	return err
}

func (s *Store) DeleteRouteConfig(ctx context.Context, modelID string) error {
	return s.deleteVersionedUnconditional(ctx, registry.ConfigRoute, modelID)
}

func (s *Store) GetProviderConfig(ctx context.Context, provider string) (*models.ProviderConfig, error) {
	var pc models.ProviderConfig
	if err := s.getEntity(ctx, kindProvider, provider, &pc); err != nil {
		return nil, err
	}
	return &pc, nil
}

func (s *Store) ListProviderConfigs(ctx context.Context) ([]models.ProviderConfig, error) {
	raws, err := s.listEntitiesRaw(ctx, kindProvider, "")
	if err != nil {
		return nil, err
	}
	out := make([]models.ProviderConfig, 0, len(raws))
	for _, r := range raws {
		var pc models.ProviderConfig
		if err := json.Unmarshal([]byte(r), &pc); err != nil {
			return nil, err
		}
		out = append(out, pc)
	}
	return out, nil
}

func (s *Store) PutProviderConfig(ctx context.Context, pc *models.ProviderConfig) error {
	cp := *pc
	_, err := s.putVersionedUnconditional(ctx, registry.ConfigProvider, cp.Provider, &cp)
	return err
}

// --- Legacy Usage -----------------------------------------------------------

func (s *Store) AppendUsage(ctx context.Context, record *models.UsageRecord) error {
	return s.appendEvent(ctx, evLegacyUsage, record.ID, record.ModelID, record.AgentID, record.Timestamp, record)
}

func (s *Store) ListUsageRecords(ctx context.Context, modelID, agentID string, since time.Time, limit int) ([]models.UsageRecord, error) {
	raws, err := s.listEventsRaw(ctx, evLegacyUsage, modelID, agentID, since, limit)
	if err != nil {
		return nil, err
	}
	out := make([]models.UsageRecord, 0, len(raws))
	for _, r := range raws {
		var u models.UsageRecord
		if err := json.Unmarshal([]byte(r), &u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

func (s *Store) GetUsageSummary(ctx context.Context, modelID, agentID, period string) (*models.UsageSummary, error) {
	var since time.Time
	now := time.Now().UTC()
	switch period {
	case "day":
		since = now.Add(-24 * time.Hour)
	case "week":
		since = now.Add(-7 * 24 * time.Hour)
	case "month":
		since = now.Add(-30 * 24 * time.Hour)
	}
	recs, err := s.ListUsageRecords(ctx, modelID, agentID, since, 0)
	if err != nil {
		return nil, err
	}
	sum := &models.UsageSummary{ModelID: modelID, AgentID: agentID, Period: period}
	var totalLatency int64
	for _, r := range recs {
		if r.InputTokens != nil {
			sum.InputTokens += *r.InputTokens
		}
		if r.OutputTokens != nil {
			sum.OutputTokens += *r.OutputTokens
		}
		if r.TotalTokens != nil {
			sum.TotalTokens += *r.TotalTokens
		}
		sum.TotalCostUSD += r.CostUSD
		sum.RequestCount++
		if r.Cached {
			sum.CacheHits++
		}
		totalLatency += int64(r.LatencyMs)
	}
	if sum.RequestCount > 0 {
		sum.AvgLatencyMs = float64(totalLatency) / float64(sum.RequestCount)
	}
	return sum, nil
}

// --- Delegations ------------------------------------------------------------

func (s *Store) AppendDelegation(ctx context.Context, d *models.Delegation) error {
	if d == nil {
		return fmt.Errorf("delegation required")
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO legacy_entities (kind, id, group_key, payload_json, updated_at_ns) VALUES (?, ?, ?, ?, ?) ON CONFLICT (kind, id) DO NOTHING`),
			kindDelegation, d.ID, d.CallerAgentID, string(raw), d.StartedAt.UTC().UnixNano(),
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return registry.ErrAlreadyExists
		}
		return nil
	})
}

func (s *Store) GetDelegation(ctx context.Context, id string) (*models.Delegation, error) {
	var d models.Delegation
	if err := s.getEntity(ctx, kindDelegation, id, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) UpdateDelegation(ctx context.Context, d *models.Delegation) error {
	if d == nil {
		return fmt.Errorf("delegation required")
	}
	return s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRowContext(
			ctx,
			s.rebind(`SELECT payload_json FROM legacy_entities WHERE kind = ? AND id = ?`),
			kindDelegation, d.ID,
		).Scan(&raw)
		if scanErrNotFound(err) {
			return registry.ErrNotFound
		}
		if err != nil {
			return err
		}
		var previous models.Delegation
		if err := json.Unmarshal([]byte(raw), &previous); err != nil {
			return err
		}
		if err := registry.ValidateDelegationTransition(&previous, d); err != nil {
			return err
		}
		nextRaw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(
			ctx,
			s.rebind(`UPDATE legacy_entities SET group_key = ?, payload_json = ?, updated_at_ns = ? WHERE kind = ? AND id = ?`),
			d.CallerAgentID, string(nextRaw), d.StartedAt.UTC().UnixNano(), kindDelegation, d.ID,
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return registry.ErrNotFound
		}
		return nil
	})
}

func (s *Store) ListDelegations(ctx context.Context, agentID string, limit int) ([]models.Delegation, error) {
	return s.queryDelegations(ctx, agentID, false, "", limit)
}

func (s *Store) ListDelegationTrace(ctx context.Context, traceID string, limit int) ([]models.Delegation, error) {
	return s.queryDelegations(ctx, "", true, traceID, limit)
}

// payloadField is the SQL of one text field of a stored payload, empty if the
// payload does not have it. PostgreSQL stores a JSON document with a zero
// character in any of its texts, but then refuses to read a field of it. That
// would fail the whole query because of one row.
func payloadField(dialect Dialect, name string) string {
	if dialect == DialectPostgres {
		return `COALESCE(replace(payload_json, '\u0000', '\ufffd')::jsonb ->> '` + name + `', '')`
	}
	return `COALESCE(json_extract(payload_json, '$.` + name + `'), '')`
}

func (s *Store) queryDelegations(ctx context.Context, agentID string, filterTrace bool, traceID string, limit int) ([]models.Delegation, error) {
	where := []string{"kind = ?"}
	args := []any{kindDelegation}
	if agentID != "" {
		where = append(where, `(group_key = ? OR `+payloadField(s.dialect, "caller_agent_id")+` = ? OR `+payloadField(s.dialect, "callee_agent_id")+` = ?)`)
		args = append(args, agentID, agentID, agentID)
	}
	if filterTrace {
		where = append(where, payloadField(s.dialect, "trace_id")+` = ?`)
		args = append(args, traceID)
	}
	q := `SELECT payload_json FROM legacy_entities WHERE ` + strings.Join(where, " AND ") + ` ORDER BY updated_at_ns DESC, id ASC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []models.Delegation{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var d models.Delegation
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) CountDelegations(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM legacy_entities WHERE kind = ?`), kindDelegation).Scan(&n)
	return n, err
}

// --- Skills & Policy Denials ------------------------------------------------

func (s *Store) AppendSkillInvocation(ctx context.Context, inv *models.SkillInvocation) error {
	if inv == nil {
		return fmt.Errorf("skill invocation required")
	}
	return s.insertEvent(ctx, evSkillInv, inv.ID, inv.AgentID, inv.SkillName, inv.StartedAt, inv, true)
}

func (s *Store) ListSkillInvocations(ctx context.Context, agentID, skillName string, limit int) ([]models.SkillInvocation, error) {
	raws, err := s.listEventsRaw(ctx, evSkillInv, agentID, skillName, time.Time{}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]models.SkillInvocation, 0, len(raws))
	for _, r := range raws {
		var inv models.SkillInvocation
		if err := json.Unmarshal([]byte(r), &inv); err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, nil
}

func (s *Store) AppendPolicyDenial(ctx context.Context, d *models.PolicyDenial) error {
	return s.appendEvent(ctx, evPolicyDeny, d.ID, d.Plane, d.AgentID, d.Timestamp, d)
}

func (s *Store) ListPolicyDenials(ctx context.Context, limit int) ([]models.PolicyDenial, error) {
	raws, err := s.listEventsRaw(ctx, evPolicyDeny, "", "", time.Time{}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]models.PolicyDenial, 0, len(raws))
	for _, r := range raws {
		var d models.PolicyDenial
		if err := json.Unmarshal([]byte(r), &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *Store) CountPolicyDenials(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM legacy_events WHERE kind = ?`), evPolicyDeny).Scan(&n)
	return n, err
}

func (s *Store) CountPolicyDenialsSince(ctx context.Context, since time.Time) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM legacy_events WHERE kind = ? AND timestamp_ns >= ?`), evPolicyDeny, since.UTC().UnixNano()).Scan(&n)
	return n, err
}

// --- IAM Role Bindings ------------------------------------------------------

func (s *Store) GetRoleBinding(ctx context.Context, id string) (*models.RoleBinding, error) {
	var rb models.RoleBinding
	if err := s.getEntity(ctx, kindRoleBinding, id, &rb); err != nil {
		return nil, err
	}
	return &rb, nil
}

func (s *Store) ListRoleBindings(ctx context.Context) ([]models.RoleBinding, error) {
	raws, err := s.listEntitiesRaw(ctx, kindRoleBinding, "")
	if err != nil {
		return nil, err
	}
	out := make([]models.RoleBinding, 0, len(raws))
	for _, r := range raws {
		var rb models.RoleBinding
		if err := json.Unmarshal([]byte(r), &rb); err != nil {
			return nil, err
		}
		out = append(out, rb)
	}
	return out, nil
}

func (s *Store) ListRoleBindingsByGroup(ctx context.Context, group string) ([]models.RoleBinding, error) {
	raws, err := s.listEntitiesRaw(ctx, kindRoleBinding, group)
	if err != nil {
		return nil, err
	}
	out := make([]models.RoleBinding, 0, len(raws))
	for _, r := range raws {
		var rb models.RoleBinding
		if err := json.Unmarshal([]byte(r), &rb); err != nil {
			return nil, err
		}
		out = append(out, rb)
	}
	return out, nil
}

func (s *Store) PutRoleBinding(ctx context.Context, rb *models.RoleBinding) error {
	cp := *rb
	_, err := s.putVersionedUnconditional(ctx, registry.ConfigRoleBinding, cp.ID, &cp)
	return err
}

func (s *Store) DeleteRoleBinding(ctx context.Context, id string) error {
	return s.deleteVersionedUnconditional(ctx, registry.ConfigRoleBinding, id)
}

// --- Tape Execution Runs & Events -------------------------------------------

func (s *Store) AppendExecutionEvent(ctx context.Context, ev *models.ExecutionEvent) (bool, error) {
	if ev == nil || ev.RunID == "" {
		return false, fmt.Errorf("execution event: run_id required")
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return false, err
	}
	inserted := false
	err = s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO execution_events (run_id, seq, received_at_ns, payload_json) VALUES (?, ?, ?, ?) ON CONFLICT (run_id, seq) DO NOTHING`),
			ev.RunID, ev.Seq, time.Now().UTC().UnixNano(), string(raw),
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			inserted = true
		}
		return nil
	})
	return inserted, err
}

func (s *Store) QuarantineExecutionEvent(ctx context.Context, q *models.QuarantinedExecutionEvent) error {
	id := fmt.Sprintf("%s_%d_%d", q.Event.RunID, q.Event.Seq, q.ReceivedAt.UTC().UnixNano())
	return s.appendEvent(ctx, evQuarantine, id, q.Event.RunID, q.Reason, q.ReceivedAt, q)
}

func (s *Store) GetExecutionRun(ctx context.Context, runID string) (*models.ExecutionRun, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT payload_json FROM execution_runs WHERE run_id = ?`), runID).Scan(&raw)
	if scanErrNotFound(err) {
		return nil, registry.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var run models.ExecutionRun
	if err := json.Unmarshal([]byte(raw), &run); err != nil {
		return nil, err
	}
	return &run, nil
}

func (s *Store) UpsertExecutionRun(ctx context.Context, run *models.ExecutionRun) error {
	if run == nil || run.RunID == "" {
		return fmt.Errorf("upsert execution run: run_id required")
	}
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	ts := run.StartedAt.UTC().UnixNano()
	if run.StartedAt.IsZero() {
		ts = time.Now().UTC().UnixNano()
	}
	return s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO execution_runs (run_id, tenant_id, agent_id, updated_at_ns, payload_json) VALUES (?, ?, ?, ?, ?) ON CONFLICT (run_id) DO UPDATE SET tenant_id = excluded.tenant_id, agent_id = excluded.agent_id, updated_at_ns = excluded.updated_at_ns, payload_json = excluded.payload_json`),
			run.RunID, run.TenantID, run.AgentID, ts, string(raw),
		)
		return err
	})
}

func (s *Store) DeleteExecutionRun(ctx context.Context, runID string) error {
	return s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM execution_runs WHERE run_id = ?`), runID)
		return err
	})
}

func (s *Store) ListExecutionRuns(ctx context.Context, tenantID, agentID string, limit int) ([]models.ExecutionRun, error) {
	var where []string
	var args []any
	if tenantID != "" {
		where = append(where, "tenant_id = ?")
		args = append(args, tenantID)
	}
	if agentID != "" {
		where = append(where, "agent_id = ?")
		args = append(args, agentID)
	}
	q := `SELECT payload_json FROM execution_runs`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY updated_at_ns DESC, run_id DESC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.ExecutionRun{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var run models.ExecutionRun
		if err := json.Unmarshal([]byte(raw), &run); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

func (s *Store) ListExecutionEvents(ctx context.Context, runID string, fromSeq int64, limit int) ([]models.ExecutionEvent, error) {
	q := `SELECT payload_json FROM execution_events WHERE run_id = ? AND seq >= ? ORDER BY seq ASC`
	args := []any{runID, fromSeq}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.ExecutionEvent{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var ev models.ExecutionEvent
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) LastIngestAt(ctx context.Context) (time.Time, error) {
	var ns sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(received_at_ns) FROM execution_events`).Scan(&ns)
	if err != nil || !ns.Valid || ns.Int64 == 0 {
		return time.Time{}, err
	}
	return time.Unix(0, ns.Int64).UTC(), nil
}

func (s *Store) AppendOperatorAudit(ctx context.Context, a *models.OperatorAudit) error {
	return s.appendEvent(ctx, evOpAudit, a.ID, a.RunID, a.Action, a.At, a)
}

func (s *Store) ListOperatorAudit(ctx context.Context, runID string, limit int) ([]models.OperatorAudit, error) {
	raws, err := s.listEventsRaw(ctx, evOpAudit, runID, "", time.Time{}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]models.OperatorAudit, 0, len(raws))
	for _, r := range raws {
		var a models.OperatorAudit
		if err := json.Unmarshal([]byte(r), &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// --- VersionedConfigurationStore & ReadIdentityAccess -----------------------

func configKindToEntityKind(kind string) (string, error) {
	switch kind {
	case registry.ConfigAgent:
		return kindAgent, nil
	case registry.ConfigRoute:
		return kindRoute, nil
	case registry.ConfigProvider:
		return kindProvider, nil
	case registry.ConfigRoleBinding:
		return kindRoleBinding, nil
	case registry.ConfigUserScopes:
		return kindUserScopes, nil
	default:
		return "", fmt.Errorf("unknown configuration kind %q", kind)
	}
}

func (s *Store) ConfigurationGeneration(ctx context.Context) (int64, error) {
	var gen int64
	err := s.db.QueryRowContext(ctx, `SELECT generation FROM configuration_head WHERE id = 1`).Scan(&gen)
	return gen, err
}

func (s *Store) GetConfiguration(ctx context.Context, kind, id string) (registry.ConfigurationRecord, error) {
	ek, err := configKindToEntityKind(kind)
	if err != nil {
		return registry.ConfigurationRecord{}, err
	}
	var payload string
	var revision int64
	var deleted int
	// One SQL statement observes payload and revision from the same snapshot.
	err = s.db.QueryRowContext(ctx, s.rebind(`SELECT e.payload_json, COALESCE(r.revision,1), COALESCE(r.deleted,0)
 FROM legacy_entities e LEFT JOIN configuration_revisions r ON r.config_key=?
 WHERE e.kind=? AND e.id=?`), kind+":"+id, ek, id).Scan(&payload, &revision, &deleted)
	if scanErrNotFound(err) {
		return registry.ConfigurationRecord{}, registry.ErrNotFound
	}
	if err != nil {
		return registry.ConfigurationRecord{}, err
	}
	if deleted != 0 {
		return registry.ConfigurationRecord{}, registry.ErrConfigurationConflict
	}
	return registry.NormalizeConfiguration(registry.ConfigurationRecord{Kind: kind, ID: id, Spec: json.RawMessage(payload)}, revision)
}

func (s *Store) PutConfiguration(ctx context.Context, rec registry.ConfigurationRecord, expectedRev, expectedGen int64) (registry.ConfigurationRecord, error) {
	if expectedRev < 0 {
		return registry.ConfigurationRecord{}, resources.ErrInvalidPrecondition
	}
	return s.putConfiguration(ctx, rec, expectedRev, expectedGen)
}

// Negative revision is confined to private legacy operator bootstraps.
func (s *Store) putConfiguration(ctx context.Context, rec registry.ConfigurationRecord, expectedRev, expectedGen int64) (registry.ConfigurationRecord, error) {
	fence, err := resources.ParseGeneration(expectedGen)
	if err != nil {
		return registry.ConfigurationRecord{}, err
	}
	ek, err := configKindToEntityKind(rec.Kind)
	if err != nil {
		return registry.ConfigurationRecord{}, err
	}
	cfgKey := rec.Kind + ":" + rec.ID
	var out registry.ConfigurationRecord
	err = s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		out = registry.ConfigurationRecord{}
		var curGen int64
		if err := tx.QueryRowContext(ctx, `SELECT generation FROM configuration_head WHERE id = 1`).Scan(&curGen); err != nil {
			return err
		}
		if !fence.Matches(curGen) || curGen < 0 || curGen == math.MaxInt64 {
			return registry.ErrConfigurationConflict
		}
		var curRev int64
		var deleted int
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT revision, deleted FROM configuration_revisions WHERE config_key = ?`), cfgKey).Scan(&curRev, &deleted)
		exists := true
		if scanErrNotFound(err) {
			exists = false
			curRev = 0
			deleted = 0
			// Legacy live objects without revision metadata still exist at revision 1.
			var present int
			if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM legacy_entities WHERE kind=? AND id=?`), ek, rec.ID).Scan(&present); err != nil {
				return err
			}
			if present > 0 {
				curRev = 1
			}
		} else if err != nil {
			return err
		}
		if expectedRev >= 0 {
			if (exists && deleted != 0 && expectedRev != 0) || ((!exists || deleted == 0) && curRev != expectedRev) {
				return registry.ErrConfigurationConflict
			}
		}
		if curRev < 0 || curRev == math.MaxInt64 {
			return registry.ErrConfigurationConflict
		}
		nextRev := curRev + 1
		normalized, err := registry.NormalizeConfiguration(rec, nextRev)
		if err != nil {
			return err
		}
		payload, groupKey := string(normalized.Spec), ""
		if rec.Kind == registry.ConfigRoleBinding {
			var binding models.RoleBinding
			if err = json.Unmarshal(normalized.Spec, &binding); err != nil {
				return err
			}
			groupKey = binding.Group
		}
		if _, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO legacy_entities (kind, id, group_key, payload_json, updated_at_ns) VALUES (?, ?, ?, ?, ?) ON CONFLICT (kind, id) DO UPDATE SET group_key = excluded.group_key, payload_json = excluded.payload_json, updated_at_ns = excluded.updated_at_ns`),
			ek, rec.ID, groupKey, payload, time.Now().UTC().UnixNano(),
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO configuration_revisions (config_key, revision, deleted) VALUES (?, ?, 0) ON CONFLICT (config_key) DO UPDATE SET revision = excluded.revision, deleted = 0`),
			cfgKey, nextRev,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE configuration_head SET generation = generation + 1 WHERE id = 1`); err != nil {
			return err
		}
		out = registry.ConfigurationRecord{
			Kind:     rec.Kind,
			ID:       rec.ID,
			Revision: nextRev,
			Spec:     json.RawMessage(payload),
		}
		return nil
	})
	return out, err
}

func (s *Store) DeleteConfiguration(ctx context.Context, kind, id string, expectedRev, expectedGen int64) error {
	if expectedRev < 0 {
		return resources.ErrInvalidPrecondition
	}
	return s.deleteConfiguration(ctx, kind, id, expectedRev, expectedGen)
}
func (s *Store) deleteConfiguration(ctx context.Context, kind, id string, expectedRev, expectedGen int64) error {
	fence, err := resources.ParseGeneration(expectedGen)
	if err != nil {
		return err
	}
	ek, err := configKindToEntityKind(kind)
	if err != nil {
		return err
	}
	cfgKey := kind + ":" + id
	return s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		var curGen int64
		if err := tx.QueryRowContext(ctx, `SELECT generation FROM configuration_head WHERE id = 1`).Scan(&curGen); err != nil {
			return err
		}
		if !fence.Matches(curGen) || curGen < 0 || curGen == math.MaxInt64 {
			return registry.ErrConfigurationConflict
		}
		var curRev int64
		var deleted int
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT revision, deleted FROM configuration_revisions WHERE config_key = ?`), cfgKey).Scan(&curRev, &deleted)
		if scanErrNotFound(err) {
			var present int
			if perr := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM legacy_entities WHERE kind = ? AND id = ?`), ek, id).Scan(&present); perr != nil {
				return perr
			}
			if present == 0 {
				return registry.ErrNotFound
			}
			curRev = 1
			deleted = 0
		} else if err != nil {
			return err
		}
		if deleted != 0 {
			return registry.ErrNotFound
		}
		if expectedRev >= 0 && curRev != expectedRev {
			return registry.ErrConfigurationConflict
		}
		if curRev <= 0 || curRev == math.MaxInt64 {
			return registry.ErrConfigurationConflict
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM legacy_entities WHERE kind = ? AND id = ?`), ek, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO configuration_revisions (config_key, revision, deleted) VALUES (?, ?, 1) ON CONFLICT (config_key) DO UPDATE SET revision = excluded.revision, deleted = 1`),
			cfgKey, curRev,
		); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE configuration_head SET generation = generation + 1 WHERE id = 1`)
		return err
	})
}

func (s *Store) ModifyUserScopes(ctx context.Context, userID string, fn func([]string) ([]string, error)) error {
	cfgKey := registry.ConfigUserScopes + ":" + userID
	return s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		var generation int64
		if err := tx.QueryRowContext(ctx, `SELECT generation FROM configuration_head WHERE id=1`).Scan(&generation); err != nil {
			return err
		}
		if generation < 0 || generation == math.MaxInt64 {
			return registry.ErrConfigurationConflict
		}
		var curScopes []string
		var raw string
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT payload_json FROM legacy_entities WHERE kind = ? AND id = ?`), kindUserScopes, userID).Scan(&raw)
		if err == nil {
			var parsed sqlUserScopes
			if uerr := json.Unmarshal([]byte(raw), &parsed); uerr != nil {
				return uerr
			}
			curScopes = parsed.Scopes
		} else if !scanErrNotFound(err) {
			return err
		}
		nextScopes, err := fn(append([]string(nil), curScopes...))
		if err != nil {
			return err
		}
		var curRev int64
		err = tx.QueryRowContext(ctx, s.rebind(`SELECT revision FROM configuration_revisions WHERE config_key=?`), cfgKey).Scan(&curRev)
		if err != nil && !scanErrNotFound(err) {
			return err
		}
		if curRev < 0 || curRev == math.MaxInt64 {
			return registry.ErrConfigurationConflict
		}
		nextRev := curRev + 1
		b, err := json.Marshal(sqlUserScopes{Scopes: append([]string(nil), nextScopes...), Revision: nextRev})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO legacy_entities (kind, id, group_key, payload_json, updated_at_ns) VALUES (?, ?, '', ?, ?) ON CONFLICT (kind, id) DO UPDATE SET payload_json = excluded.payload_json, updated_at_ns = excluded.updated_at_ns`),
			kindUserScopes, userID, string(b), time.Now().UTC().UnixNano(),
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			ctx,
			s.rebind(`INSERT INTO configuration_revisions (config_key, revision, deleted) VALUES (?, ?, 0) ON CONFLICT (config_key) DO UPDATE SET revision = excluded.revision, deleted = 0`),
			cfgKey, nextRev,
		); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE configuration_head SET generation = generation + 1 WHERE id = 1`)
		return err
	})
}

// ReadIdentityAccess returns role bindings, manual grants, and configuration
// generation from one consistent SQL snapshot, that of a single statement. In a
// PostgreSQL transaction each statement would have its own, and a gateway call,
// which checks its caller several times, would wait for every step of it.
func (s *Store) ReadIdentityAccess(ctx context.Context, principal string) ([]models.RoleBinding, []string, int64, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT kind, generation, payload_json FROM (
 SELECT '' AS kind, '' AS id, generation, '' AS payload_json FROM configuration_head WHERE id = 1
 UNION ALL SELECT kind, id, 0, payload_json FROM legacy_entities WHERE kind = ? AND id = ?
 UNION ALL SELECT kind, id, 0, payload_json FROM legacy_entities WHERE kind = ?
) AS access ORDER BY kind, id`), kindUserScopes, principal, kindRoleBinding)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	bindings := []models.RoleBinding{}
	var manual sqlUserScopes
	generation := int64(-1)
	for rows.Next() {
		var kind, payload string
		var n int64
		if err := rows.Scan(&kind, &n, &payload); err != nil {
			return nil, nil, 0, err
		}
		switch kind {
		case kindRoleBinding:
			var binding models.RoleBinding
			err = json.Unmarshal([]byte(payload), &binding)
			bindings = append(bindings, binding)
		case kindUserScopes:
			err = json.Unmarshal([]byte(payload), &manual)
		default:
			generation = n
		}
		if err != nil {
			return nil, nil, 0, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, 0, err
	}
	if generation < 0 {
		return nil, nil, 0, sql.ErrNoRows
	}
	return bindings, manual.Scopes, generation, nil
}

func (s *Store) putVersionedUnconditional(ctx context.Context, kind, id string, v any) (registry.ConfigurationRecord, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return registry.ConfigurationRecord{}, err
	}
	return s.putConfiguration(ctx, registry.ConfigurationRecord{Kind: kind, ID: id, Spec: raw}, -1, resources.BootstrapGeneration().ExpectedGeneration())
}

func (s *Store) deleteVersionedUnconditional(ctx context.Context, kind, id string) error {
	return s.deleteConfiguration(ctx, kind, id, -1, resources.BootstrapGeneration().ExpectedGeneration())
}
