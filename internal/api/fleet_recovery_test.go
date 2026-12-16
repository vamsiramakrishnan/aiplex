package api

import (
	"context"
	"errors"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Pause a DELETE between removing the rollout and cleaning up its claims.
// Another administrator can already reuse the ID at this point.
type fleetDelayedCleanup struct {
	resources.Store
	deleted chan struct{}
	resume  chan struct{}
}

func (s fleetDelayedCleanup) Delete(ctx context.Context, tenant, kind, id string, rev uint64) error {
	err := s.Store.Delete(ctx, tenant, kind, id, rev)
	if err == nil && kind == fleet.KindRollout {
		close(s.deleted)
		<-s.resume
	}
	return err
}

func TestFleetRecreateDuringClaimCleanup(t *testing.T) {
	for _, state := range []fleet.RolloutState{fleet.StatePreparing, fleet.StateCompleted} {
		t.Run(string(state), func(t *testing.T) {
			f := interruptAfterFirstClaim(t)
			body := rolloutBody("r1", "canary", "early")
			if state == fleet.StateCompleted {
				f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, ""), 200, "")
				f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "promote", "reason": "approved", "override_gate": true}, rev(2)), 200, "")
				f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "complete", "reason": "approved", "override_gate": true}, rev(3)), 200, "")
			}
			current, _ := f.rolloutRecord("r1")
			device := f.enroll("ta-admin", 1, "canary")
			delayed := fleetDelayedCleanup{f.store, make(chan struct{}), make(chan struct{})}
			f.h.Store = delayed
			done := make(chan fleetResp, 1)
			go func() {
				r, _ := f.doErr("ta-admin", "DELETE", "/rollouts/r1", nil, rev(current.Revision))
				done <- r
			}()
			select {
			case <-delayed.deleted:
			case r := <-done:
				t.Fatalf("rollout delete failed: %d %s", r.status, r.body)
			}
			recreated, err := f.doErr("ta-admin", "PUT", "/rollouts/r1", body, "")
			close(delayed.resume)
			f.want(<-done, 204, "")
			if err != nil {
				t.Fatal(err)
			}
			f.want(recreated, 200, "")
			if got := f.deviceRollout(device); got != "r1" {
				t.Fatalf("device lost the replacement rollout after delayed cleanup: got %q", got)
			}
			for _, ring := range []string{"canary", "early"} {
				f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", ring), ""), 409, "FLEET_ROLLOUT_OVERLAP")
			}
			// A lost create reply can be retried even after a delete/recreate.
			again := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, ""), 200, "")
			if again.revision() != recreated.revision() {
				t.Fatalf("recreated rollout changed on retry: %s", again.body)
			}
		})
	}
}

func TestFleetCreateRetryStopsAtLaterRevision(t *testing.T) {
	f := interruptAfterFirstClaim(t)
	body := rolloutBody("r1", "canary", "early")
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, ""), 200, "")
	body["display_name"] = "Edited after activation"
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, rev(2)), 200, "")
	// Even an exact match for today's spec is not a replay of the create.
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, ""), 409, "FLEET_ROLLOUT_EXISTS")
}

func TestFleetConcurrentResumeObservesPause(t *testing.T) {
	f := interruptAfterFirstClaim(t)
	body := rolloutBody("r1", "canary", "early")
	hs := f.hook()
	pause, paused, release := fleetPauseOnce(t, func(rec resources.Record) bool {
		return rec.Kind == fleet.KindRollout && rec.ID == "r1"
	})
	hs.beforePut = func(rec resources.Record, expected uint64) error {
		if expected == 1 {
			pause(rec, expected)
		}
		return nil
	}
	done := make(chan fleetResp, 1)
	go func() {
		r, _ := f.doErr("ta-admin", "PUT", "/rollouts/r1", body, "")
		done <- r
	}()
	select {
	case <-paused:
	case r := <-done:
		t.Fatalf("resume did not reach activation: %d %s", r.status, r.body)
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, ""), 200, "")
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "pause", "reason": "investigate"}, rev(2)), 200, "")
	release()
	raced := f.want(<-done, 409, "FLEET_ROLLOUT_EXISTS")
	if raced.details()["state"] != "paused" {
		t.Fatalf("resume failed to report intervening pause: %s", raced.body)
	}
}

type fleetLostActivationReply struct{ resources.Store }

func (s fleetLostActivationReply) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	saved, err := s.Store.Put(ctx, rec, expected)
	if err == nil && rec.Kind == fleet.KindRollout && expected == 1 {
		return resources.Record{}, errors.New("lost activation reply")
	}
	return saved, err
}

func TestFleetLostActivationReplyAfterRingRetirement(t *testing.T) {
	f := newFleetFx(t)
	f.seedLifecycle()
	body := rolloutBody("r1", "canary")
	restore := f.variant(func(h *ConnectedHandler) { h.Store = fleetLostActivationReply{h.Store} })
	lost := f.do("ta-admin", "PUT", "/rollouts/r1", body, "")
	restore()
	f.want(lost, 503, "FLEET_UNAVAILABLE")
	f.setRetired("canary", 1, true)
	revision := f.store.KindVersion("ta", fleet.KindClaim)
	replay := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", body, ""), 200, "")
	if replay.revision() != 2 || f.store.KindVersion("ta", fleet.KindClaim) != revision {
		t.Fatalf("replay rewrote the active rollout or its claims: %s", replay.body)
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary"), ""), 409, "FLEET_RING_RETIRED")
}
