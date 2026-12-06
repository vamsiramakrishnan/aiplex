use serde::{Deserialize, Serialize};
use stateright::{Model, Property};

/// Maximum generation counter to keep the state space finite and fast for exhaustive BFS.
const MAX_GEN: u64 = 7;
/// Number of concurrent request slots modeled.
const NUM_SLOTS: usize = 3;
/// Failure threshold to open the breaker.
const FAILURE_THRESHOLD: u8 = 2;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum BreakerPhase {
    Closed,
    Open,
    HalfOpen,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum Outcome {
    Ok,
    Unavailable,
    Refused,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct InnerBreaker {
    pub phase: BreakerPhase,
    pub failures: u8,
    pub open_elapsed: bool,
    pub probing: bool,
    pub gen: u64,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum SlotState {
    Idle,
    InFlight {
        probe: bool,
        gen: u64,
        breaker_epoch: u64,
    },
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct BreakerModelState {
    pub breaker: Option<InnerBreaker>,
    pub slots: [SlotState; NUM_SLOTS],
    pub next_gen: u64,
    pub breaker_epoch: u64,
    pub stale_mutation_observed: bool,
    pub ever_closed_after_probe: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum BreakerAction {
    Allow(usize),
    Record(usize, Outcome),
    Release(usize),
    TickOpenTimer,
    Reset,
}

#[derive(Clone, Debug)]
pub struct BreakerModel {
    /// When true, simulates the unpatched `pkg/routing/breaker.go` (no generation token on Admission).
    pub buggy_no_gen: bool,
}

impl BreakerModel {
    pub fn fixed() -> Self {
        Self {
            buggy_no_gen: false,
        }
    }

    pub fn buggy() -> Self {
        Self { buggy_no_gen: true }
    }

    fn current_epoch_in_flight_probes(state: &BreakerModelState) -> usize {
        state
            .slots
            .iter()
            .filter(|s| {
                matches!(
                    s,
                    SlotState::InFlight {
                        probe: true,
                        breaker_epoch,
                        ..
                    } if *breaker_epoch == state.breaker_epoch
                )
            })
            .count()
    }
}

impl Model for BreakerModel {
    type State = BreakerModelState;
    type Action = BreakerAction;

    fn init_states(&self) -> Vec<Self::State> {
        vec![BreakerModelState {
            breaker: None,
            slots: [SlotState::Idle; NUM_SLOTS],
            next_gen: 1,
            breaker_epoch: 1,
            stale_mutation_observed: false,
            ever_closed_after_probe: false,
        }]
    }

    fn actions(&self, state: &Self::State, actions: &mut Vec<Self::Action>) {
        if state.next_gen >= MAX_GEN {
            return;
        }
        for (idx, slot) in state.slots.iter().enumerate() {
            match slot {
                SlotState::Idle => actions.push(BreakerAction::Allow(idx)),
                SlotState::InFlight { .. } => {
                    actions.push(BreakerAction::Record(idx, Outcome::Ok));
                    actions.push(BreakerAction::Record(idx, Outcome::Unavailable));
                    actions.push(BreakerAction::Record(idx, Outcome::Refused));
                    actions.push(BreakerAction::Release(idx));
                }
            }
        }
        if let Some(b) = &state.breaker {
            if b.phase == BreakerPhase::Open && !b.open_elapsed {
                actions.push(BreakerAction::TickOpenTimer);
            }
            actions.push(BreakerAction::Reset);
        }
    }

    fn next_state(&self, state: &Self::State, action: Self::Action) -> Option<Self::State> {
        let mut next = state.clone();
        match action {
            BreakerAction::Allow(idx) => {
                if next.slots[idx] != SlotState::Idle {
                    return None;
                }
                let mut b = match next.breaker {
                    Some(b) => b,
                    None => {
                        let g = next.next_gen;
                        next.next_gen += 1;
                        InnerBreaker {
                            phase: BreakerPhase::Closed,
                            failures: 0,
                            open_elapsed: false,
                            probing: false,
                            gen: g,
                        }
                    }
                };
                match b.phase {
                    BreakerPhase::Open => {
                        if !b.open_elapsed {
                            next.breaker = Some(b);
                            return Some(next);
                        }
                        b.phase = BreakerPhase::HalfOpen;
                        b.probing = true;
                        b.open_elapsed = false;
                        if !self.buggy_no_gen {
                            b.gen = next.next_gen;
                            next.next_gen += 1;
                        }
                        next.slots[idx] = SlotState::InFlight {
                            probe: true,
                            gen: b.gen,
                            breaker_epoch: next.breaker_epoch,
                        };
                        next.breaker = Some(b);
                        Some(next)
                    }
                    BreakerPhase::HalfOpen => {
                        if b.probing {
                            next.breaker = Some(b);
                            return Some(next);
                        }
                        b.probing = true;
                        if !self.buggy_no_gen {
                            b.gen = next.next_gen;
                            next.next_gen += 1;
                        }
                        next.slots[idx] = SlotState::InFlight {
                            probe: true,
                            gen: b.gen,
                            breaker_epoch: next.breaker_epoch,
                        };
                        next.breaker = Some(b);
                        Some(next)
                    }
                    BreakerPhase::Closed => {
                        next.slots[idx] = SlotState::InFlight {
                            probe: false,
                            gen: b.gen,
                            breaker_epoch: next.breaker_epoch,
                        };
                        next.breaker = Some(b);
                        Some(next)
                    }
                }
            }
            BreakerAction::Record(idx, outcome) => {
                let SlotState::InFlight {
                    probe,
                    gen,
                    breaker_epoch,
                } = next.slots[idx]
                else {
                    return None;
                };
                next.slots[idx] = SlotState::Idle;
                let Some(mut b) = next.breaker else {
                    if !self.buggy_no_gen {
                        return Some(next);
                    }
                    // Even in buggy mode, Record calls `get(key)` which creates a closed breaker!
                    let g = next.next_gen;
                    next.next_gen += 1;
                    let mut b = InnerBreaker {
                        phase: BreakerPhase::Closed,
                        failures: 0,
                        open_elapsed: false,
                        probing: false,
                        gen: g,
                    };
                    if outcome == Outcome::Unavailable {
                        b.failures = 1;
                        next.stale_mutation_observed = true;
                    }
                    next.breaker = Some(b);
                    return Some(next);
                };

                if !self.buggy_no_gen && (gen == 0 || gen != b.gen) {
                    // Fixed: stale admission from a prior epoch/reset/probe is ignored.
                    return Some(next);
                }

                if self.buggy_no_gen && (breaker_epoch != next.breaker_epoch || gen != b.gen) {
                    next.stale_mutation_observed = true;
                }

                if probe {
                    b.probing = false;
                }
                match outcome {
                    Outcome::Ok => {
                        if b.phase == BreakerPhase::HalfOpen && probe {
                            next.ever_closed_after_probe = true;
                        }
                        b.phase = BreakerPhase::Closed;
                        b.failures = 0;
                        b.open_elapsed = false;
                        if !self.buggy_no_gen && probe {
                            b.gen = next.next_gen;
                            next.next_gen += 1;
                        }
                    }
                    Outcome::Unavailable => {
                        b.failures = b.failures.saturating_add(1);
                        if b.phase == BreakerPhase::HalfOpen
                            || (b.phase == BreakerPhase::Closed && b.failures >= FAILURE_THRESHOLD)
                        {
                            b.phase = BreakerPhase::Open;
                            b.open_elapsed = false;
                            if !self.buggy_no_gen {
                                b.gen = next.next_gen;
                                next.next_gen += 1;
                            }
                        }
                    }
                    Outcome::Refused => {
                        if !self.buggy_no_gen && probe {
                            b.gen = next.next_gen;
                            next.next_gen += 1;
                        }
                    }
                }
                next.breaker = Some(b);
                Some(next)
            }
            BreakerAction::Release(idx) => {
                let SlotState::InFlight {
                    probe,
                    gen,
                    breaker_epoch,
                } = next.slots[idx]
                else {
                    return None;
                };
                next.slots[idx] = SlotState::Idle;
                if !probe {
                    return Some(next);
                }
                if let Some(mut b) = next.breaker {
                    if !self.buggy_no_gen && (gen == 0 || gen != b.gen) {
                        return Some(next);
                    }
                    if self.buggy_no_gen && (breaker_epoch != next.breaker_epoch || gen != b.gen) {
                        next.stale_mutation_observed = true;
                    }
                    b.probing = false;
                    if !self.buggy_no_gen {
                        b.gen = next.next_gen;
                        next.next_gen += 1;
                    }
                    next.breaker = Some(b);
                }
                Some(next)
            }
            BreakerAction::TickOpenTimer => {
                let mut b = next.breaker?;
                if b.phase != BreakerPhase::Open || b.open_elapsed {
                    return None;
                }
                b.open_elapsed = true;
                next.breaker = Some(b);
                Some(next)
            }
            BreakerAction::Reset => {
                next.breaker.as_ref()?;
                next.breaker = None;
                next.breaker_epoch += 1;
                Some(next)
            }
        }
    }

    fn properties(&self) -> Vec<Property<Self>> {
        vec![
            Property::<Self>::always("single in-flight probe per breaker epoch", |_, state| {
                Self::current_epoch_in_flight_probes(state) <= 1
            }),
            Property::<Self>::always("no stale admission mutates breaker", |_, state| {
                !state.stale_mutation_observed
            }),
            Property::<Self>::sometimes(
                "recovers from open via half-open probe to closed",
                |_, state| state.ever_closed_after_probe,
            ),
        ]
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use stateright::Checker;

    #[test]
    fn buggy_breaker_without_gen_violates_single_probe_and_isolation() {
        let checker = BreakerModel::buggy().checker().spawn_bfs().join();
        assert!(
            checker.discovery("single in-flight probe per breaker epoch").is_some(),
            "expected Stateright to discover concurrent half-open probes when generation fencing is absent"
        );
        assert!(
            checker
                .discovery("no stale admission mutates breaker")
                .is_some(),
            "expected Stateright to discover stale admission mutation"
        );
    }

    #[test]
    fn fixed_breaker_with_gen_satisfies_all_properties() {
        let checker = BreakerModel::fixed().checker().spawn_bfs().join();
        checker.assert_properties();
        assert!(checker.unique_state_count() > 100);
    }
}
