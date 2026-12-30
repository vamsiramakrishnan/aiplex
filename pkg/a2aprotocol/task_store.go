package a2aprotocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	KindTaskOwner    = "a2a-task-owner"
	KindContextOwner = "a2a-context-owner"

	maxCoordinateBytes = 512
	maxBindAttempts    = 10
)

var (
	ErrTaskNotFound  = errors.New("a2a task not found")
	ErrTaskForbidden = errors.New("a2a task owned by another caller")
	ErrTaskInvalid   = errors.New("invalid a2a task ownership record")
)

// TaskOwner binds an A2A task_id at an agent to its initiating tenant, principal,
// optional delegated actor, and optional access point. Two tasks are at the same agent if
// they have the same ConnectionID or the same Endpoint, which is the address of the agent.
// Letter case and a slash at the end make no difference there, because operators write one
// address in several ways. Bind sets CreatedAt and ExpiresAt.
type TaskOwner struct {
	TaskID        string    `json:"task_id"`
	TenantID      string    `json:"tenant_id"`
	PrincipalID   string    `json:"principal_id"`
	ActorID       string    `json:"actor_id,omitempty"`
	AccessPointID string    `json:"access_point_id,omitempty"`
	ConnectionID  string    `json:"connection_id"`
	Endpoint      string    `json:"endpoint,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// sameAgent tells whether two tasks are at one agent. An owner without an endpoint counts
// for every agent: version 2.2.0 stores none, and its connection can have moved since.
func (o TaskOwner) sameAgent(other TaskOwner) bool {
	return o.ConnectionID == other.ConnectionID || o.Endpoint == "" || other.Endpoint == "" ||
		strings.EqualFold(strings.TrimSuffix(o.Endpoint, "/"), strings.TrimSuffix(other.Endpoint, "/"))
}

func (o TaskOwner) validate() error {
	switch {
	case !ValidTaskID(o.TaskID):
		return fmt.Errorf("%w: invalid task_id", ErrTaskInvalid)
	case !validCoordinate(o.TenantID), !validCoordinate(o.PrincipalID), !validCoordinate(o.ConnectionID):
		return fmt.Errorf("%w: tenant_id, principal_id, and connection_id are required", ErrTaskInvalid)
	case o.ActorID != "" && !validCoordinate(o.ActorID), o.AccessPointID != "" && !validCoordinate(o.AccessPointID):
		return fmt.Errorf("%w: invalid actor_id or access_point_id", ErrTaskInvalid)
	}
	return nil
}

// ResourceTaskStore keeps who started an A2A task in a resources.Store, which the
// replicas share. A task is a task ID at one agent: two agents can each have a task with
// the same ID.
//
// It keeps the owners for good. How long a task lives is the agent's decision, and whoever
// sends a task ID that the agent still knows continues that task and gets its history,
// so an ID must not pass to another caller. Expiry would save no rows either: a store
// keeps the row of a deleted record for its revision.
type ResourceTaskStore struct {
	store resources.Store
	clock func() time.Time
	kind  string // the resource kind of the records
}

// storedTask is the record of one task ID. Version 2.2.0 knows one owner per task ID:
// it reads the embedded fields and refuses everybody else, also at other agents.
type storedTask struct {
	TaskOwner
	// Others are the owners of the tasks with this ID at other agents and connections.
	Others []TaskOwner `json:"others,omitempty"`
}

func (t storedTask) owners() []TaskOwner { return append([]TaskOwner{t.TaskOwner}, t.Others...) }

// keptForGood is the expiry in every record. Version 2.2.0 requires one and deletes
// a record whose expiry has passed.
var keptForGood = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

// TaskStoreOption configures a ResourceTaskStore.
type TaskStoreOption func(*ResourceTaskStore)

// WithTaskClock overrides the clock used for timestamps.
func WithTaskClock(clock func() time.Time) TaskStoreOption {
	return func(s *ResourceTaskStore) { s.clock = clock }
}

// WithContextOwners makes the store keep who started an A2A context instead of a task.
// The context ID travels in TaskOwner.TaskID. The records are apart from those of tasks.
func WithContextOwners() TaskStoreOption {
	return func(s *ResourceTaskStore) { s.kind = KindContextOwner }
}

// NewResourceTaskStore returns a ResourceTaskStore over store.
func NewResourceTaskStore(store resources.Store, opts ...TaskStoreOption) *ResourceTaskStore {
	s := &ResourceTaskStore{store: store, clock: time.Now, kind: KindTaskOwner}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Bind makes the caller the owner of the task. The owner can bind it again; for anybody
// else it returns ErrTaskForbidden. The first of several callers who bind a task at the
// same time gets it, on whichever replica they are.
func (s *ResourceTaskStore) Bind(ctx context.Context, caller TaskOwner) error {
	for range maxBindAttempts {
		task, revision, err := s.load(ctx, caller)
		if err != nil && !errors.Is(err, ErrTaskNotFound) {
			return err
		}
		caller.CreatedAt, caller.ExpiresAt = s.clock().UTC(), keptForGood
		switch {
		case revision == 0:
			task.TaskOwner = caller
		case slices.ContainsFunc(task.owners(), func(o TaskOwner) bool {
			return o.ConnectionID == caller.ConnectionID && o.Endpoint == caller.Endpoint
		}):
			return nil
		default:
			task.Others = append(task.Others, caller)
			task.ExpiresAt = keptForGood
		}
		spec, err := json.Marshal(task)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrTaskInvalid, err)
		}
		_, err = s.store.Put(ctx, resources.Record{TenantID: caller.TenantID, Kind: s.kind, ID: caller.TaskID, Spec: spec}, revision)
		if !errors.Is(err, resources.ErrConflict) {
			return err
		}
		// Another caller has written the record since it was read.
	}
	return resources.ErrConflict
}

// VerifyOwner returns nil if the caller owns the task, ErrTaskForbidden if another
// caller does, and ErrTaskNotFound if nobody does.
func (s *ResourceTaskStore) VerifyOwner(ctx context.Context, caller TaskOwner) error {
	_, _, err := s.load(ctx, caller)
	return err
}

// load reads the record of a task ID and checks who owns the task at the agent, as
// VerifyOwner does.
func (s *ResourceTaskStore) load(ctx context.Context, caller TaskOwner) (task storedTask, revision uint64, err error) {
	if s == nil || s.store == nil {
		return task, 0, ErrTaskInvalid
	}
	if err = caller.validate(); err != nil {
		return task, 0, err
	}
	rec, err := s.store.Get(ctx, caller.TenantID, s.kind, caller.TaskID)
	if errors.Is(err, resources.ErrNotFound) {
		return task, 0, ErrTaskNotFound
	}
	if err != nil {
		return task, 0, err
	}
	if err = json.Unmarshal(rec.Spec, &task); err != nil {
		return task, 0, fmt.Errorf("%w: corrupt stored task ownership", ErrTaskInvalid)
	}
	err = ErrTaskNotFound
	for _, owner := range task.owners() {
		switch {
		case owner.TaskID != caller.TaskID || owner.validate() != nil:
			return task, 0, fmt.Errorf("%w: corrupt stored task ownership", ErrTaskInvalid)
		case !owner.sameAgent(caller):
		case owner.PrincipalID != caller.PrincipalID || owner.ActorID != caller.ActorID:
			return task, 0, ErrTaskForbidden
		default:
			err = nil
		}
	}
	return task, rec.Revision, err
}

func validCoordinate(value string) bool {
	if value == "" || len(value) > maxCoordinateBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
