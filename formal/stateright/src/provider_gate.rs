use std::collections::BTreeMap;

use stateright::{Model, Property};

const NUM_SCOPES: usize = 3;
const MAX_SCOPES: usize = 2;
const NUM_SLOTS: usize = 2;
const MAX_GEN: u64 = 4;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum StorePhase {
    Cooling,
    HalfOpen,
    Stale,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct StoreObs {
    pub obs_id: u8,
    pub phase: StorePhase,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct ScopeEntry {
    pub obs_id: u8,
    pub cleared: bool,
    pub probing: bool,
    pub probe_timed_out: bool,
    pub gen: u64,
}

impl ScopeEntry {
    fn is_live_probe(self) -> bool {
        self.probing && !self.probe_timed_out
    }

    fn evict_tier(self, store_phase: Option<StorePhase>) -> u8 {
        if !self.is_live_probe() && store_phase == Some(StorePhase::Stale) {
            return 0; // stale, lossless to drop
        }
        if !self.is_live_probe() && !self.cleared {
            return 1; // pure cooling or timed-out probe, lossless to re-derive from Store
        }
        if !self.is_live_probe() && self.cleared {
            return 2; // cleared within max_age
        }
        3 // active live probe
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct ProbeSlot {
    pub scope: usize,
    pub gen: u64,
    pub timed_out: bool,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct GateModelState {
    pub store: [Option<StoreObs>; NUM_SCOPES],
    pub scopes: BTreeMap<usize, ScopeEntry>,
    /// Bounded LRU order of keys currently in `scopes` (oldest at index 0).
    pub lru: Vec<usize>,
    pub slots: [Option<ProbeSlot>; NUM_SLOTS],
    pub next_gen: u64,
    pub next_obs: u8,
    pub evicted_live_probe_while_non_probing_existed: bool,
    pub evicted_cleared_while_cooling_existed: bool,
    pub ever_cleared_after_probe: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum GateAction {
    ObserveLimit(usize),
    AdvanceHalfOpen(usize),
    AdvanceStale(usize),
    Admit {
        slot: usize,
        scope: usize,
        buggy_victim: Option<usize>,
    },
    RespondOk(usize),
    Done(usize),
    ProbeTimeout(usize),
}

#[derive(Clone, Debug)]
pub struct GateModel {
    /// When true, simulates `pkg/providerlimits/gate.go` arbitrary map-key eviction (`for k := range g.scopes { delete(g.scopes, k); break }`).
    pub buggy_arbitrary_evict: bool,
}

impl GateModel {
    pub fn fixed() -> Self {
        Self {
            buggy_arbitrary_evict: false,
        }
    }

    pub fn buggy() -> Self {
        Self {
            buggy_arbitrary_evict: true,
        }
    }

    fn touch_lru(lru: &mut Vec<usize>, scope: usize) {
        lru.retain(|&k| k != scope);
        lru.push(scope);
    }

    fn remove_lru(lru: &mut Vec<usize>, scope: usize) {
        lru.retain(|&k| k != scope);
    }

    fn live_probes_for_scope(state: &GateModelState, scope: usize) -> usize {
        state
            .slots
            .iter()
            .filter(|s| matches!(s, Some(p) if p.scope == scope && !p.timed_out))
            .count()
    }

    fn best_evict_victim(state: &GateModelState) -> Option<usize> {
        state
            .scopes
            .iter()
            .min_by_key(|(&k, entry)| {
                let phase = state.store[k].map(|o| o.phase);
                let lru_rank = state.lru.iter().position(|&x| x == k).unwrap_or(usize::MAX);
                (entry.evict_tier(phase), lru_rank, entry.obs_id, k)
            })
            .map(|(&k, _)| k)
    }
}

impl Model for GateModel {
    type State = GateModelState;
    type Action = GateAction;

    fn init_states(&self) -> Vec<Self::State> {
        vec![GateModelState {
            store: [None; NUM_SCOPES],
            scopes: BTreeMap::new(),
            lru: Vec::new(),
            slots: [None; NUM_SLOTS],
            next_gen: 1,
            next_obs: 1,
            evicted_live_probe_while_non_probing_existed: false,
            evicted_cleared_while_cooling_existed: false,
            ever_cleared_after_probe: false,
        }]
    }

    fn actions(&self, state: &Self::State, actions: &mut Vec<Self::Action>) {
        if state.next_gen >= MAX_GEN || state.next_obs >= 5 {
            return;
        }
        for (scope, entry) in state.store.iter().enumerate() {
            match entry {
                None => actions.push(GateAction::ObserveLimit(scope)),
                Some(obs) => match obs.phase {
                    StorePhase::Cooling => actions.push(GateAction::AdvanceHalfOpen(scope)),
                    StorePhase::HalfOpen => actions.push(GateAction::AdvanceStale(scope)),
                    StorePhase::Stale => {}
                },
            }
        }
        if let Some(slot) = state.slots.iter().position(|s| s.is_none()) {
            for scope in 0..NUM_SCOPES {
                if state.store[scope].is_some() {
                    let needs_evict =
                        !state.scopes.contains_key(&scope) && state.scopes.len() >= MAX_SCOPES;
                    if self.buggy_arbitrary_evict && needs_evict {
                        for &victim in state.scopes.keys() {
                            actions.push(GateAction::Admit {
                                slot,
                                scope,
                                buggy_victim: Some(victim),
                            });
                        }
                    } else {
                        actions.push(GateAction::Admit {
                            slot,
                            scope,
                            buggy_victim: None,
                        });
                    }
                }
            }
        }
        for (slot, entry) in state.slots.iter().enumerate() {
            if let Some(p) = entry {
                actions.push(GateAction::RespondOk(slot));
                actions.push(GateAction::Done(slot));
                if !p.timed_out {
                    actions.push(GateAction::ProbeTimeout(slot));
                }
            }
        }
    }

    fn next_state(&self, state: &Self::State, action: Self::Action) -> Option<Self::State> {
        let mut next = state.clone();
        match action {
            GateAction::ObserveLimit(scope) => {
                if next.store[scope].is_some() {
                    return None;
                }
                next.store[scope] = Some(StoreObs {
                    obs_id: next.next_obs,
                    phase: StorePhase::Cooling,
                });
                next.next_obs += 1;
                Some(next)
            }
            GateAction::AdvanceHalfOpen(scope) => {
                let mut obs = next.store[scope]?;
                if obs.phase != StorePhase::Cooling {
                    return None;
                }
                obs.phase = StorePhase::HalfOpen;
                next.store[scope] = Some(obs);
                Some(next)
            }
            GateAction::AdvanceStale(scope) => {
                let mut obs = next.store[scope]?;
                if obs.phase != StorePhase::HalfOpen {
                    return None;
                }
                obs.phase = StorePhase::Stale;
                next.store[scope] = Some(obs);
                Some(next)
            }
            GateAction::Admit {
                slot,
                scope,
                buggy_victim,
            } => {
                if next.slots[slot].is_some() {
                    return None;
                }
                let obs = next.store[scope]?;

                let mut st = match next.scopes.get(&scope).copied() {
                    Some(existing) if existing.obs_id == obs.obs_id => existing,
                    existing => {
                        if existing.is_none() && next.scopes.len() >= MAX_SCOPES {
                            let victim = if self.buggy_arbitrary_evict {
                                buggy_victim?
                            } else {
                                Self::best_evict_victim(&next)?
                            };
                            if let Some(v_entry) = next.scopes.get(&victim).copied() {
                                let has_non_probing =
                                    next.scopes.values().any(|e| !e.is_live_probe());
                                if v_entry.is_live_probe() && has_non_probing {
                                    next.evicted_live_probe_while_non_probing_existed = true;
                                }
                                let has_cooling_or_stale = next.scopes.iter().any(|(&k, e)| {
                                    !e.is_live_probe()
                                        && (!e.cleared
                                            || next.store[k].map(|o| o.phase)
                                                == Some(StorePhase::Stale))
                                });
                                let victim_is_stale =
                                    next.store[victim].map(|o| o.phase) == Some(StorePhase::Stale);
                                if !v_entry.is_live_probe()
                                    && v_entry.cleared
                                    && !victim_is_stale
                                    && has_cooling_or_stale
                                {
                                    next.evicted_cleared_while_cooling_existed = true;
                                }
                            }
                            next.scopes.remove(&victim);
                            Self::remove_lru(&mut next.lru, victim);
                        }
                        ScopeEntry {
                            obs_id: obs.obs_id,
                            cleared: false,
                            probing: false,
                            probe_timed_out: false,
                            gen: 0,
                        }
                    }
                };
                Self::touch_lru(&mut next.lru, scope);

                if !st.cleared && obs.phase == StorePhase::Cooling {
                    next.scopes.insert(scope, st);
                    return (next != *state).then_some(next);
                }
                if st.cleared || obs.phase == StorePhase::Stale {
                    next.scopes.insert(scope, st);
                    return (next != *state).then_some(next);
                }
                if st.probing && !st.probe_timed_out {
                    next.scopes.insert(scope, st);
                    return (next != *state).then_some(next);
                }

                let gen = next.next_gen;
                next.next_gen += 1;
                st.probing = true;
                st.probe_timed_out = false;
                st.gen = gen;
                next.scopes.insert(scope, st);
                next.slots[slot] = Some(ProbeSlot {
                    scope,
                    gen,
                    timed_out: false,
                });
                Some(next)
            }
            GateAction::RespondOk(slot) => {
                let p = next.slots[slot]?;
                next.slots[slot] = None;
                if let Some(mut st) = next.scopes.get(&p.scope).copied() {
                    if st.gen == p.gen {
                        st.probing = false;
                        st.probe_timed_out = false;
                        st.cleared = true;
                        Self::touch_lru(&mut next.lru, p.scope);
                        next.scopes.insert(p.scope, st);
                        next.ever_cleared_after_probe = true;
                    }
                }
                Some(next)
            }
            GateAction::Done(slot) => {
                let p = next.slots[slot]?;
                next.slots[slot] = None;
                if let Some(mut st) = next.scopes.get(&p.scope).copied() {
                    if st.gen == p.gen {
                        st.probing = false;
                        st.probe_timed_out = false;
                        Self::touch_lru(&mut next.lru, p.scope);
                        next.scopes.insert(p.scope, st);
                    }
                }
                Some(next)
            }
            GateAction::ProbeTimeout(slot) => {
                let mut p = next.slots[slot]?;
                if p.timed_out {
                    return None;
                }
                p.timed_out = true;
                next.slots[slot] = Some(p);
                if let Some(mut st) = next.scopes.get(&p.scope).copied() {
                    if st.gen == p.gen {
                        st.probe_timed_out = true;
                        next.scopes.insert(p.scope, st);
                    }
                }
                Some(next)
            }
        }
    }

    fn properties(&self) -> Vec<Property<Self>> {
        vec![
            Property::<Self>::always("scope table stays within max_scopes", |_, state| {
                state.scopes.len() <= MAX_SCOPES
            }),
            Property::<Self>::always(
                "live probe is never evicted while non-probing scope exists",
                |_, state| !state.evicted_live_probe_while_non_probing_existed,
            ),
            Property::<Self>::always(
                "cleared scope is never evicted while cooling/stale scope exists",
                |_, state| !state.evicted_cleared_while_cooling_existed,
            ),
            Property::<Self>::always(
                "at most one live probe per scope while probing scopes fit capacity",
                |_, state| {
                    let total_live_probes: usize = (0..NUM_SCOPES)
                        .map(|s| Self::live_probes_for_scope(state, s))
                        .sum();
                    if total_live_probes <= MAX_SCOPES {
                        (0..NUM_SCOPES).all(|s| Self::live_probes_for_scope(state, s) <= 1)
                    } else {
                        true
                    }
                },
            ),
            Property::<Self>::sometimes("recovers via probe to cleared state", |_, state| {
                state.ever_cleared_after_probe
            }),
        ]
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use stateright::Checker;

    #[test]
    fn buggy_arbitrary_evict_violates_probe_and_cleared_safety() {
        let checker = GateModel::buggy().checker().spawn_bfs().join();
        assert!(
            checker
                .discovery("live probe is never evicted while non-probing scope exists")
                .is_some(),
            "expected Stateright to find arbitrary eviction dropping an active probe"
        );
        assert!(
            checker
                .discovery("cleared scope is never evicted while cooling/stale scope exists")
                .is_some(),
            "expected Stateright to find arbitrary eviction dropping a cleared scope"
        );
        assert!(
            checker
                .discovery("at most one live probe per scope while probing scopes fit capacity")
                .is_some(),
            "expected Stateright to find duplicate concurrent probes on one scope"
        );
    }

    #[test]
    fn fixed_priority_evict_satisfies_all_properties() {
        let checker = GateModel::fixed().checker().spawn_bfs().join();
        checker.assert_properties();
        assert!(checker.unique_state_count() > 100);
    }
}
