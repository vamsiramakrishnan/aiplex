package sqlstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"pgregory.net/rapid"
)

// TestPropertyStoresAreObservablyEquivalent drives the same random sequence of
// registry operations against the memory store and the SQLite store and
// requires every call to return the same error class and the same value.
// With AIPLEX_TEST_POSTGRES_DSN set, a PostgreSQL store (one fresh schema per
// case) joins the comparison.
//
// Results whose order the registry.Store contract leaves open (ListAgents,
// ListRoleBindings, ListRoleBindingsByGroup) are compared as sets; lists the
// contract orders (most recent first) are compared in order.
//
// Configuration revision numbers are not compared across stores: the contract
// (registry.ConfigurationRecord) only promises that a revision is never
// reused, and the stores number tombstones differently (memory and Firestore
// consume a revision on delete, SQL keeps the deleted revision). Instead each
// store is checked on its own: once an agent or role binding has been written
// again, its revision is strictly greater than any revision read before.
func TestPropertyStoresAreObservablyEquivalent(t *testing.T) {
	postgres := os.Getenv("AIPLEX_TEST_POSTGRES_DSN") != ""
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		stores := map[string]registry.Store{
			"memory": registry.NewMemoryStore(),
			"sqlite": openSQLiteForProperty(rt),
		}
		if postgres {
			// One connection per check, closed when the check ends: rapid
			// runs many checks, and an open pool per check exhausts the
			// server's max_connections.
			dsn, drop := postgresCheckSchema(rt)
			defer drop()
			s, err := Open(ctx, DialectPostgres, dsn, WithPool(PoolConfig{MaxOpenConns: 1, MaxIdleConns: 1}))
			if err != nil {
				rt.Fatalf("open postgres: %v", err)
			}
			defer func() { _ = s.Close() }()
			stores["postgres"] = s
		}
		m := &equivalenceMachine{ctx: ctx, stores: stores, base: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)}
		rt.Repeat(m.actions())
	})
}

func openSQLiteForProperty(rt *rapid.T) *Store {
	s, err := Open(context.Background(), DialectSQLite, ":memory:")
	if err != nil {
		rt.Fatalf("open sqlite: %v", err)
	}
	rt.Cleanup(func() { _ = s.Close() })
	return s
}

type equivalenceMachine struct {
	ctx    context.Context
	stores map[string]registry.Store
	base   time.Time
	seq    int // distinct policy-denial IDs

	// Per store and configuration key: the last revision read, and whether a
	// write has happened since.
	lastRev map[string]int64
	written map[string]bool
}

// checkRevision enforces "a revision is never reused" for one store and key.
func (m *equivalenceMachine) checkRevision(t *rapid.T, store, key string, rev int64) {
	k := store + "/" + key
	if m.lastRev == nil {
		m.lastRev, m.written = map[string]int64{}, map[string]bool{}
	}
	if last, seen := m.lastRev[k]; seen {
		if rev < last || (m.written[key+"@"+store] && rev == last) {
			t.Fatalf("%s: %s revision went from %d to %d after a write", store, key, last, rev)
		}
	}
	m.lastRev[k] = rev
	m.written[key+"@"+store] = false
}

func (m *equivalenceMachine) wrote(key string) {
	if m.written == nil {
		m.lastRev, m.written = map[string]int64{}, map[string]bool{}
	}
	for name := range m.stores {
		m.written[key+"@"+name] = true
	}
}

var (
	eqAgentIDs   = []string{"agent-a", "agent-b", "agent-c"}
	eqBindingIDs = []string{"rb-1", "rb-2", "rb-3"}
	eqGroups     = []string{"admins", "devs"}
	eqUsers      = []string{"user-1", "user-2"}
	eqDelegIDs   = []string{"del-1", "del-2", "del-3"}
	eqScopes     = []string{"mcp:tools:search", "llm:model:gpt", "aiplex:runs:read"}
	eqStatuses   = []string{"pending", "running", "completed", "failed"}
)

// errClass reduces an error to what callers branch on.
func errClass(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, registry.ErrNotFound):
		return "not_found"
	case errors.Is(err, registry.ErrAlreadyExists):
		return "already_exists"
	default:
		return "error"
	}
}

// observe runs op on every store and fails when any two disagree. op returns
// the value to compare (already normalized) and the error.
func (m *equivalenceMachine) observe(t *rapid.T, what string, op func(registry.Store) (any, error)) {
	m.observeNamed(t, what, func(_ string, s registry.Store) (any, error) { return op(s) })
}

func (m *equivalenceMachine) observeNamed(t *rapid.T, what string, op func(string, registry.Store) (any, error)) {
	var refName, ref string
	names := make([]string, 0, len(m.stores))
	for name := range m.stores {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		v, err := op(name, m.stores[name])
		if err != nil {
			v = nil
		}
		raw, merr := json.Marshal(v)
		if merr != nil {
			t.Fatalf("%s: marshal %s result: %v", what, name, merr)
		}
		got := errClass(err) + " " + string(raw)
		if refName == "" {
			refName, ref = name, got
			continue
		}
		if got != ref {
			t.Fatalf("%s: %s and %s disagree\n  %s: %s\n  %s: %s", what, refName, name, refName, ref, name, got)
		}
	}
}

func (m *equivalenceMachine) at(t *rapid.T, label string) time.Time {
	return m.base.Add(time.Duration(rapid.IntRange(0, 3600).Draw(t, label)) * time.Second)
}

func drawScopes(t *rapid.T, label string) []string {
	return rapid.SliceOfDistinct(rapid.SampledFrom(eqScopes), rapid.ID[string]).Draw(t, label)
}

// nonNil makes an empty result compare equal to a nil one: the memory store
// returns nil for "no rows" where SQL returns an empty slice, and handlers
// treat both as an empty list.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func sortedByKey[T any](items []T, key func(T) string) []T {
	out := append([]T{}, items...)
	sort.Slice(out, func(i, j int) bool { return key(out[i]) < key(out[j]) })
	return out
}

func (m *equivalenceMachine) actions() map[string]func(*rapid.T) {
	return map[string]func(*rapid.T){
		"PutAgent": func(t *rapid.T) {
			a := models.Agent{
				ClientID:      rapid.SampledFrom(eqAgentIDs).Draw(t, "id"),
				DisplayName:   rapid.StringMatching(`[a-z]{0,6}`).Draw(t, "name"),
				AuthMethod:    "client_credentials",
				GrantTypes:    []string{"client_credentials"},
				AllowedScopes: drawScopes(t, "scopes"),
				TenantID:      rapid.SampledFrom([]string{"", "acme"}).Draw(t, "tenant"),
				RegisteredAt:  m.at(t, "registered"),
			}
			m.wrote("agent/" + a.ClientID)
			m.observe(t, "PutAgent", func(s registry.Store) (any, error) {
				cp := a
				return nil, s.PutAgent(m.ctx, &cp)
			})
		},
		"GetAgent": func(t *rapid.T) {
			id := rapid.SampledFrom(eqAgentIDs).Draw(t, "id")
			m.observeNamed(t, "GetAgent "+id, func(name string, s registry.Store) (any, error) {
				a, err := s.GetAgent(m.ctx, id)
				if err != nil {
					return nil, err
				}
				m.checkRevision(t, name, "agent/"+id, a.Revision)
				a.Revision, a.ResourceVersion = 0, 0
				return a, nil
			})
		},
		"DeleteAgent": func(t *rapid.T) {
			id := rapid.SampledFrom(eqAgentIDs).Draw(t, "id")
			m.wrote("agent/" + id)
			m.observe(t, "DeleteAgent "+id, func(s registry.Store) (any, error) { return nil, s.DeleteAgent(m.ctx, id) })
		},
		"ListAgents": func(t *rapid.T) {
			m.observe(t, "ListAgents", func(s registry.Store) (any, error) {
				out, err := s.ListAgents(m.ctx)
				for i := range out {
					out[i].Revision, out[i].ResourceVersion = 0, 0
				}
				return sortedByKey(out, func(a models.Agent) string { return a.ClientID }), err
			})
		},
		"PutRoleBinding": func(t *rapid.T) {
			rb := models.RoleBinding{
				ID:        rapid.SampledFrom(eqBindingIDs).Draw(t, "id"),
				Group:     rapid.SampledFrom(eqGroups).Draw(t, "group"),
				Role:      rapid.SampledFrom([]models.IAMRole{models.RoleAdmin, models.RoleViewer}).Draw(t, "role"),
				Scopes:    drawScopes(t, "scopes"),
				CreatedAt: m.at(t, "created"),
				CreatedBy: "operator",
			}
			m.wrote("rb/" + rb.ID)
			m.observe(t, "PutRoleBinding", func(s registry.Store) (any, error) {
				cp := rb
				return nil, s.PutRoleBinding(m.ctx, &cp)
			})
		},
		"GetRoleBinding": func(t *rapid.T) {
			id := rapid.SampledFrom(eqBindingIDs).Draw(t, "id")
			m.observeNamed(t, "GetRoleBinding "+id, func(name string, s registry.Store) (any, error) {
				rb, err := s.GetRoleBinding(m.ctx, id)
				if err != nil {
					return nil, err
				}
				m.checkRevision(t, name, "rb/"+id, rb.Revision)
				rb.Revision = 0
				return rb, nil
			})
		},
		"DeleteRoleBinding": func(t *rapid.T) {
			id := rapid.SampledFrom(eqBindingIDs).Draw(t, "id")
			m.wrote("rb/" + id)
			m.observe(t, "DeleteRoleBinding "+id, func(s registry.Store) (any, error) { return nil, s.DeleteRoleBinding(m.ctx, id) })
		},
		"ListRoleBindings": func(t *rapid.T) {
			m.observe(t, "ListRoleBindings", func(s registry.Store) (any, error) {
				out, err := s.ListRoleBindings(m.ctx)
				for i := range out {
					out[i].Revision = 0
				}
				return sortedByKey(out, func(rb models.RoleBinding) string { return rb.ID }), err
			})
		},
		"ListRoleBindingsByGroup": func(t *rapid.T) {
			g := rapid.SampledFrom(eqGroups).Draw(t, "group")
			m.observe(t, "ListRoleBindingsByGroup "+g, func(s registry.Store) (any, error) {
				out, err := s.ListRoleBindingsByGroup(m.ctx, g)
				for i := range out {
					out[i].Revision = 0
				}
				return sortedByKey(out, func(rb models.RoleBinding) string { return rb.ID }), err
			})
		},
		"SetUserScopes": func(t *rapid.T) {
			u := rapid.SampledFrom(eqUsers).Draw(t, "user")
			scopes := drawScopes(t, "scopes")
			m.observe(t, "SetUserScopes "+u, func(s registry.Store) (any, error) {
				return nil, s.SetUserScopes(m.ctx, u, append([]string(nil), scopes...))
			})
		},
		"GetUserScopes": func(t *rapid.T) {
			u := rapid.SampledFrom(eqUsers).Draw(t, "user")
			m.observe(t, "GetUserScopes "+u, func(s registry.Store) (any, error) {
				out, err := s.GetUserScopes(m.ctx, u)
				return nonNil(out), err
			})
		},
		"AppendDelegation": func(t *rapid.T) {
			started := m.at(t, "started")
			d := models.Delegation{
				ID:            rapid.SampledFrom(eqDelegIDs).Draw(t, "id"),
				CallerAgentID: rapid.SampledFrom(eqAgentIDs).Draw(t, "caller"),
				CalleeAgentID: rapid.SampledFrom(eqAgentIDs).Draw(t, "callee"),
				TaskType:      "research",
				Status:        "pending",
				StartedAt:     started,
				ReportedAt:    started,
			}
			m.observe(t, "AppendDelegation "+d.ID, func(s registry.Store) (any, error) {
				cp := d
				return nil, s.AppendDelegation(m.ctx, &cp)
			})
		},
		"UpdateDelegation": func(t *rapid.T) {
			id := rapid.SampledFrom(eqDelegIDs).Draw(t, "id")
			status := rapid.SampledFrom(eqStatuses).Draw(t, "status")
			m.observe(t, "UpdateDelegation "+id+" -> "+status, func(s registry.Store) (any, error) {
				cur, err := s.GetDelegation(m.ctx, id)
				if err != nil {
					// Updating an unknown delegation must fail the same way everywhere.
					return nil, s.UpdateDelegation(m.ctx, &models.Delegation{ID: id, Status: status})
				}
				next := *cur
				next.Status = status
				return nil, s.UpdateDelegation(m.ctx, &next)
			})
		},
		"GetDelegation": func(t *rapid.T) {
			id := rapid.SampledFrom(eqDelegIDs).Draw(t, "id")
			m.observe(t, "GetDelegation "+id, func(s registry.Store) (any, error) { return s.GetDelegation(m.ctx, id) })
		},
		"ListDelegations": func(t *rapid.T) {
			agent := rapid.SampledFrom(append([]string{""}, eqAgentIDs...)).Draw(t, "agent")
			limit := rapid.IntRange(0, 4).Draw(t, "limit")
			m.observe(t, fmt.Sprintf("ListDelegations %q limit %d", agent, limit), func(s registry.Store) (any, error) {
				out, err := s.ListDelegations(m.ctx, agent, limit)
				return nonNil(out), err
			})
		},
		"CountDelegations": func(t *rapid.T) {
			m.observe(t, "CountDelegations", func(s registry.Store) (any, error) { return s.CountDelegations(m.ctx) })
		},
		"AppendPolicyDenial": func(t *rapid.T) {
			m.seq++
			d := models.PolicyDenial{
				ID:        fmt.Sprintf("deny-%03d", m.seq),
				Timestamp: m.at(t, "at"),
				Plane:     "llmplex",
				AgentID:   rapid.SampledFrom(eqAgentIDs).Draw(t, "agent"),
				Action:    "llm:model:gpt",
				Scope:     "llm:model:gpt",
				Reason:    "scope_missing",
				RequestID: fmt.Sprintf("req-%d", m.seq),
			}
			m.observe(t, "AppendPolicyDenial "+d.ID, func(s registry.Store) (any, error) {
				cp := d
				return nil, s.AppendPolicyDenial(m.ctx, &cp)
			})
		},
		"ListPolicyDenials": func(t *rapid.T) {
			limit := rapid.IntRange(0, 4).Draw(t, "limit")
			m.observe(t, fmt.Sprintf("ListPolicyDenials limit %d", limit), func(s registry.Store) (any, error) {
				out, err := s.ListPolicyDenials(m.ctx, limit)
				return nonNil(out), err
			})
		},
		"CountPolicyDenialsSince": func(t *rapid.T) {
			since := m.at(t, "since")
			m.observe(t, "CountPolicyDenialsSince", func(s registry.Store) (any, error) {
				return s.CountPolicyDenialsSince(m.ctx, since)
			})
		},
	}
}

// postgresCheckSchema creates a fresh schema for one rapid check and returns
// its DSN and a function that drops it and closes the admin connection.
// postgresTestDSN keeps its connection until the whole test ends, which
// exhausts max_connections across many checks.
func postgresCheckSchema(rt *rapid.T) (string, func()) {
	raw := os.Getenv("AIPLEX_TEST_POSTGRES_DSN")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		rt.Fatalf("test DSN must be a postgres URL")
	}
	db, err := sql.Open("pgx", raw)
	if err != nil {
		rt.Fatalf("open admin connection: %v", err)
	}
	db.SetMaxOpenConns(1)
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		_ = db.Close()
		rt.Fatalf("schema name: %v", err)
	}
	// A random name keeps concurrent checks and packages on one server apart.
	schema := "aiplex_prop_" + hex.EncodeToString(suffix)
	if _, err := db.Exec(`CREATE SCHEMA ` + schema); err != nil {
		_ = db.Close()
		rt.Fatalf("create schema: %v", err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	return u.String(), func() {
		_, _ = db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		_ = db.Close()
	}
}
