use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};
use stateright::{Model, Property};

const BUDGET_LIMIT: i64 = 10;
const CONCURRENCY_LIMIT: i64 = 1;
const PARENT_BOUND: i64 = 4;
const CHILD_BOUND: i64 = 4;
const MAX_OUTBOX_GEN: u64 = 3;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AttemptState {
    Absent,
    Denied,
    Admitted,
    Dispatching,
    Unknown,
    Settled,
    Aborted,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ModelVer {
    PinnedV1,
    MismatchV2,
    Missing,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum OutboxStatus {
    Absent,
    Pending,
    Processing,
    Settled,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct AttemptSlot {
    pub state: AttemptState,
    pub bound: i64,
    pub actual: Option<i64>,
    pub fence: u64,
    pub claim_count: u64,
    pub concurrency_demand: i64,
    pub concurrency_owner: Option<usize>,
    pub concurrency_refs: i64,
    pub require_model_version: bool,
    pub settled_model: Option<ModelVer>,
}

impl AttemptSlot {
    fn new(bound: i64) -> Self {
        Self {
            state: AttemptState::Absent,
            bound,
            actual: None,
            fence: 0,
            claim_count: 0,
            concurrency_demand: 0,
            concurrency_owner: None,
            concurrency_refs: 0,
            require_model_version: true,
            settled_model: None,
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct OutboxEntry {
    pub status: OutboxStatus,
    pub tokens: i64,
    pub model: ModelVer,
    pub require_model_version: bool,
    pub lease_owner: Option<usize>,
    pub lease_active: bool,
    pub backoff_active: bool,
    pub generation: u64,
    pub attempts: u64,
}

impl OutboxEntry {
    fn absent() -> Self {
        Self {
            status: OutboxStatus::Absent,
            tokens: 0,
            model: ModelVer::Missing,
            require_model_version: false,
            lease_owner: None,
            lease_active: false,
            backoff_active: false,
            generation: 0,
            attempts: 0,
        }
    }
}

/// What a worker of release 2.2 remembers between its transactions.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct WorkerFlight {
    pub attempt_idx: usize,
    pub generation: u64,
    pub settled_ok: Option<bool>,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct QuotaState {
    pub attempts: [AttemptSlot; 2],
    pub budget_held: i64,
    pub budget_consumed: i64,
    pub concurrency_active: i64,
    pub outbox: [OutboxEntry; 2],
    pub older_workers: [Option<WorkerFlight>; 2],
    pub ever_settled_on_mismatch: bool,
    pub ever_double_settled: bool,
    pub ever_stale_worker_overwrote: bool,
    pub ever_released_permit_with_active_refs: bool,
    pub ever_crash_recovered_outbox: bool,
    pub ever_finished_older_work: bool,
    pub ever_parent_settled_before_child: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum QuotaAction {
    Admit {
        idx: usize,
        with_parent: bool,
    },
    ClaimDispatch(usize),
    MarkUnknown(usize),
    Abort(usize),
    SettleDirect {
        idx: usize,
        model: ModelVer,
    },
    /// Accepts evidence without settling it.
    EnqueueTerminal {
        idx: usize,
        model: ModelVer,
    },
    /// Accepts evidence and settles it in the same transaction. If that fails,
    /// a second transaction stores the evidence and when to try again.
    CompleteTerminal {
        idx: usize,
        model: ModelVer,
        fails: bool,
    },
    /// Settles and acknowledges accepted evidence in one transaction, or records
    /// when to try again.
    ProcessTerminal {
        idx: usize,
        fails: bool,
    },
    /// Release 2.2 leased an event, settled it and acknowledged that in three
    /// transactions. During a rolling upgrade its workers share the outbox.
    OlderWorkerLease {
        worker: usize,
        idx: usize,
    },
    OlderWorkerSettle(usize),
    OlderWorkerAck(usize),
    OlderWorkerCrashAfterSettle(usize),
    ExpireLease(usize),
    ExpireBackoff(usize),
}

#[derive(Clone, Debug, Default)]
pub struct QuotaModel;

impl QuotaModel {
    fn model_error(require_version: bool, observed: ModelVer) -> bool {
        if require_version && observed == ModelVer::Missing {
            return true;
        }
        observed == ModelVer::MismatchV2
    }

    fn settle_attempt(state: &mut QuotaState, idx: usize, tokens: i64, model: ModelVer) -> bool {
        let slot = state.attempts[idx];
        if Self::model_error(slot.require_model_version, model) {
            return false;
        }
        if slot.fence == 0 {
            return false;
        }
        if slot.state == AttemptState::Settled {
            // Idempotent only if identical settlement; mismatch is conflict.
            return slot.actual == Some(tokens) && slot.settled_model == Some(model);
        }
        if slot.state != AttemptState::Dispatching && slot.state != AttemptState::Unknown {
            return false;
        }
        // Release held budget and add actual consumption.
        state.budget_held -= slot.bound;
        state.budget_consumed += tokens;

        // Release concurrency following pkg/quotaplex/concurrency.go releaseConcurrency.
        if let Some(owner_idx) = slot.concurrency_owner {
            let owner = &mut state.attempts[owner_idx];
            if owner.concurrency_refs < 1 {
                return false;
            }
            owner.concurrency_refs -= 1;
            if owner.concurrency_refs == 0
                && (owner.state == AttemptState::Settled || owner.state == AttemptState::Aborted)
            {
                state.concurrency_active -= owner.concurrency_demand;
            }
        } else if slot.concurrency_refs == 0 {
            state.concurrency_active -= slot.concurrency_demand;
        }

        if idx == 0
            && state.attempts[1].state != AttemptState::Absent
            && state.attempts[1].state != AttemptState::Settled
            && state.attempts[1].state != AttemptState::Aborted
            && state.attempts[0].concurrency_refs > 0
        {
            state.ever_parent_settled_before_child = true;
        }

        state.attempts[idx].state = AttemptState::Settled;
        state.attempts[idx].actual = Some(tokens);
        state.attempts[idx].settled_model = Some(model);

        if state.attempts[0].concurrency_refs > 0 && state.concurrency_active == 0 {
            state.ever_released_permit_with_active_refs = true;
        }
        true
    }

    fn accept(state: &mut QuotaState, idx: usize, model: ModelVer) -> bool {
        let slot = state.attempts[idx];
        if state.outbox[idx].status != OutboxStatus::Absent
            || (slot.state != AttemptState::Dispatching && slot.state != AttemptState::Unknown)
        {
            return false;
        }
        state.outbox[idx] = OutboxEntry {
            status: OutboxStatus::Pending,
            tokens: 3,
            model,
            require_model_version: slot.require_model_version,
            ..OutboxEntry::absent()
        };
        true
    }

    /// An event is due unless it waits for its next try or an older worker's lease.
    fn due(ob: &OutboxEntry) -> bool {
        ob.generation < MAX_OUTBOX_GEN
            && match ob.status {
                OutboxStatus::Pending => !ob.backoff_active,
                OutboxStatus::Processing => !ob.lease_active,
                OutboxStatus::Absent | OutboxStatus::Settled => false,
            }
    }

    fn settle_evidence(state: &mut QuotaState, idx: usize) -> bool {
        let ob = state.outbox[idx];
        let was_settled = state.attempts[idx].state == AttemptState::Settled;
        let consumed = state.budget_consumed;
        let mismatch = Self::model_error(ob.require_model_version, ob.model);
        let ok = !mismatch && Self::settle_attempt(state, idx, ob.tokens, ob.model);
        if ok && mismatch {
            state.ever_settled_on_mismatch = true;
        }
        if was_settled && state.budget_consumed != consumed {
            state.ever_double_settled = true;
        }
        ok
    }

    /// The settlement and its acknowledgement of this version, which commit
    /// together. The new generation fences an older worker.
    fn settle_and_acknowledge(state: &mut QuotaState, idx: usize, fails: bool) {
        let left_by_older_worker = state.outbox[idx].status == OutboxStatus::Processing
            && state.attempts[idx].state == AttemptState::Settled;
        let ok = !fails && Self::settle_evidence(state, idx);
        let ob = &mut state.outbox[idx];
        ob.generation += 1;
        ob.attempts += 1;
        ob.lease_owner = None;
        ob.lease_active = false;
        ob.backoff_active = !ok;
        ob.status = if ok {
            OutboxStatus::Settled
        } else {
            OutboxStatus::Pending
        };
        if ok && left_by_older_worker {
            state.ever_finished_older_work = true;
        }
    }
}

impl Model for QuotaModel {
    type State = QuotaState;
    type Action = QuotaAction;

    fn init_states(&self) -> Vec<Self::State> {
        vec![QuotaState {
            attempts: [
                AttemptSlot::new(PARENT_BOUND),
                AttemptSlot::new(CHILD_BOUND),
            ],
            budget_held: 0,
            budget_consumed: 0,
            concurrency_active: 0,
            outbox: [OutboxEntry::absent(), OutboxEntry::absent()],
            older_workers: [None, None],
            ever_settled_on_mismatch: false,
            ever_double_settled: false,
            ever_stale_worker_overwrote: false,
            ever_released_permit_with_active_refs: false,
            ever_crash_recovered_outbox: false,
            ever_finished_older_work: false,
            ever_parent_settled_before_child: false,
        }]
    }

    fn actions(&self, state: &Self::State, actions: &mut Vec<Self::Action>) {
        for idx in 0..2 {
            let slot = state.attempts[idx];
            if slot.state == AttemptState::Absent {
                actions.push(QuotaAction::Admit {
                    idx,
                    with_parent: false,
                });
                if idx == 1 {
                    actions.push(QuotaAction::Admit {
                        idx,
                        with_parent: true,
                    });
                }
            }
            if slot.state == AttemptState::Admitted {
                actions.push(QuotaAction::ClaimDispatch(idx));
                actions.push(QuotaAction::Abort(idx));
            }
            if slot.state == AttemptState::Dispatching {
                actions.push(QuotaAction::MarkUnknown(idx));
            }
            if slot.state == AttemptState::Dispatching || slot.state == AttemptState::Unknown {
                actions.push(QuotaAction::SettleDirect {
                    idx,
                    model: ModelVer::PinnedV1,
                });
                actions.push(QuotaAction::SettleDirect {
                    idx,
                    model: ModelVer::MismatchV2,
                });
                if state.outbox[idx].status == OutboxStatus::Absent {
                    for model in [ModelVer::PinnedV1, ModelVer::MismatchV2] {
                        actions.push(QuotaAction::EnqueueTerminal { idx, model });
                        for fails in [false, true] {
                            actions.push(QuotaAction::CompleteTerminal { idx, model, fails });
                        }
                    }
                }
            }

            let ob = state.outbox[idx];
            if Self::due(&ob) {
                for fails in [false, true] {
                    actions.push(QuotaAction::ProcessTerminal { idx, fails });
                }
                for (worker, flight) in state.older_workers.iter().enumerate() {
                    if flight.is_none() {
                        actions.push(QuotaAction::OlderWorkerLease { worker, idx });
                    }
                }
            }
            if ob.status == OutboxStatus::Processing && ob.lease_active {
                actions.push(QuotaAction::ExpireLease(idx));
            }
            if ob.status == OutboxStatus::Pending && ob.backoff_active {
                actions.push(QuotaAction::ExpireBackoff(idx));
            }
        }

        for (worker, flight) in state.older_workers.iter().enumerate() {
            if let Some(f) = flight {
                if f.settled_ok.is_none() {
                    actions.push(QuotaAction::OlderWorkerSettle(worker));
                } else {
                    actions.push(QuotaAction::OlderWorkerAck(worker));
                    if f.settled_ok == Some(true) {
                        actions.push(QuotaAction::OlderWorkerCrashAfterSettle(worker));
                    }
                }
            }
        }
    }

    fn next_state(&self, state: &Self::State, action: Self::Action) -> Option<Self::State> {
        let mut next = state.clone();
        match action {
            QuotaAction::Admit { idx, with_parent } => {
                if next.attempts[idx].state != AttemptState::Absent {
                    return None;
                }
                let bound = next.attempts[idx].bound;
                let avail = BUDGET_LIMIT - next.budget_held - next.budget_consumed;
                if avail < bound {
                    return None;
                }
                if with_parent {
                    let parent = next.attempts[0];
                    if parent.state != AttemptState::Admitted
                        && parent.state != AttemptState::Dispatching
                    {
                        return None;
                    }
                    if next.concurrency_active < 1 || next.concurrency_active > CONCURRENCY_LIMIT {
                        return None;
                    }
                    next.attempts[0].concurrency_refs += 1;
                    next.attempts[idx].concurrency_demand = 0;
                    next.attempts[idx].concurrency_owner = Some(0);
                } else {
                    if next.concurrency_active + 1 > CONCURRENCY_LIMIT {
                        return None;
                    }
                    next.concurrency_active += 1;
                    next.attempts[idx].concurrency_demand = 1;
                    next.attempts[idx].concurrency_owner = None;
                }
                next.budget_held += bound;
                next.attempts[idx].state = AttemptState::Admitted;
                Some(next)
            }
            QuotaAction::ClaimDispatch(idx) => {
                if next.attempts[idx].state != AttemptState::Admitted {
                    return None;
                }
                next.attempts[idx].state = AttemptState::Dispatching;
                next.attempts[idx].fence = 1;
                next.attempts[idx].claim_count += 1;
                Some(next)
            }
            QuotaAction::MarkUnknown(idx) => {
                if next.attempts[idx].state != AttemptState::Dispatching {
                    return None;
                }
                next.attempts[idx].state = AttemptState::Unknown;
                Some(next)
            }
            QuotaAction::Abort(idx) => {
                let slot = next.attempts[idx];
                if slot.state != AttemptState::Admitted {
                    return None;
                }
                next.budget_held -= slot.bound;
                if let Some(owner_idx) = slot.concurrency_owner {
                    next.attempts[owner_idx].concurrency_refs -= 1;
                    if next.attempts[owner_idx].concurrency_refs == 0
                        && (next.attempts[owner_idx].state == AttemptState::Settled
                            || next.attempts[owner_idx].state == AttemptState::Aborted)
                    {
                        next.concurrency_active -= next.attempts[owner_idx].concurrency_demand;
                    }
                } else if slot.concurrency_refs == 0 {
                    next.concurrency_active -= slot.concurrency_demand;
                }
                next.attempts[idx].state = AttemptState::Aborted;
                if next.attempts[0].concurrency_refs > 0 && next.concurrency_active == 0 {
                    next.ever_released_permit_with_active_refs = true;
                }
                Some(next)
            }
            QuotaAction::SettleDirect { idx, model } => {
                let was_settled = next.attempts[idx].state == AttemptState::Settled;
                let prev_consumed = next.budget_consumed;
                let ok = Self::settle_attempt(&mut next, idx, 3, model);
                if !ok {
                    return None;
                }
                if Self::model_error(next.attempts[idx].require_model_version, model) {
                    next.ever_settled_on_mismatch = true;
                }
                if was_settled && next.budget_consumed != prev_consumed {
                    next.ever_double_settled = true;
                }
                Some(next)
            }
            QuotaAction::EnqueueTerminal { idx, model } => {
                Self::accept(&mut next, idx, model).then_some(next)
            }
            QuotaAction::CompleteTerminal { idx, model, fails } => {
                if !Self::accept(&mut next, idx, model) {
                    return None;
                }
                Self::settle_and_acknowledge(&mut next, idx, fails);
                Some(next)
            }
            QuotaAction::ProcessTerminal { idx, fails } => {
                if !Self::due(&next.outbox[idx]) {
                    return None;
                }
                Self::settle_and_acknowledge(&mut next, idx, fails);
                Some(next)
            }
            QuotaAction::OlderWorkerLease { worker, idx } => {
                let ob = &mut next.outbox[idx];
                if next.older_workers[worker].is_some() || !Self::due(ob) {
                    return None;
                }
                ob.generation += 1;
                ob.attempts += 1;
                ob.status = OutboxStatus::Processing;
                ob.lease_owner = Some(worker);
                ob.lease_active = true;
                next.older_workers[worker] = Some(WorkerFlight {
                    attempt_idx: idx,
                    generation: ob.generation,
                    settled_ok: None,
                });
                Some(next)
            }
            QuotaAction::OlderWorkerSettle(worker) => {
                let mut flight = next.older_workers[worker]?;
                if flight.settled_ok.is_some() {
                    return None;
                }
                flight.settled_ok = Some(Self::settle_evidence(&mut next, flight.attempt_idx));
                next.older_workers[worker] = Some(flight);
                Some(next)
            }
            QuotaAction::OlderWorkerAck(worker) => {
                let flight = next.older_workers[worker]?;
                let ok = flight.settled_ok?;
                next.older_workers[worker] = None;
                let idx = flight.attempt_idx;
                let was_attempt_settled = next.attempts[idx].state == AttemptState::Settled;
                let ob = &mut next.outbox[idx];
                if ob.status == OutboxStatus::Settled {
                    // Idempotent completion, even if stale worker finished late; never clobbers Settled.
                    return Some(next);
                }
                if ob.lease_owner != Some(worker) || ob.generation != flight.generation {
                    // ErrRecoveryLeaseLost: stale worker blocked from modifying outbox work.
                    return Some(next);
                }
                ob.lease_owner = None;
                ob.lease_active = false;
                if ok {
                    if ob.attempts > 1 && was_attempt_settled {
                        next.ever_crash_recovered_outbox = true;
                    }
                    ob.status = OutboxStatus::Settled;
                    ob.backoff_active = false;
                } else {
                    ob.status = OutboxStatus::Pending;
                    ob.backoff_active = true;
                }
                Some(next)
            }
            QuotaAction::OlderWorkerCrashAfterSettle(worker) => {
                let flight = next.older_workers[worker]?;
                if flight.settled_ok != Some(true) {
                    return None;
                }
                next.older_workers[worker] = None;
                Some(next)
            }
            QuotaAction::ExpireLease(idx) => {
                let ob = &mut next.outbox[idx];
                if ob.status != OutboxStatus::Processing || !ob.lease_active {
                    return None;
                }
                ob.lease_active = false;
                Some(next)
            }
            QuotaAction::ExpireBackoff(idx) => {
                let ob = &mut next.outbox[idx];
                if ob.status != OutboxStatus::Pending || !ob.backoff_active {
                    return None;
                }
                ob.backoff_active = false;
                Some(next)
            }
        }
    }

    fn properties(&self) -> Vec<Property<Self>> {
        vec![
            Property::<Self>::always("at most one dispatch claim per attempt", |_, state| {
                state
                    .attempts
                    .iter()
                    .all(|a| a.claim_count <= 1 && a.fence <= 1)
            }),
            Property::<Self>::always(
                "budget held and consumed stay non-negative and bounded",
                |_, state| {
                    state.budget_held >= 0
                        && state.budget_consumed >= 0
                        && state.budget_held + state.budget_consumed <= BUDGET_LIMIT
                },
            ),
            Property::<Self>::always(
                "concurrency active stays within [0, limit] and honors parent refs",
                |_, state| {
                    let child_live = matches!(
                        state.attempts[1].state,
                        AttemptState::Admitted | AttemptState::Dispatching | AttemptState::Unknown
                    ) && state.attempts[1].concurrency_owner == Some(0);
                    let parent_holds = if state.attempts[0].concurrency_refs > 0 || child_live {
                        state.concurrency_active >= 1
                    } else {
                        true
                    };
                    state.concurrency_active >= 0
                        && state.concurrency_active <= CONCURRENCY_LIMIT
                        && parent_holds
                        && !state.ever_released_permit_with_active_refs
                },
            ),
            Property::<Self>::always("model version mismatch never settles", |_, state| {
                !state.ever_settled_on_mismatch
            }),
            Property::<Self>::always(
                "outbox never double-settles or lets stale worker overwrite",
                |_, state| {
                    !state.ever_double_settled
                        && !state.ever_stale_worker_overwrote
                        && state.outbox.iter().enumerate().all(|(idx, ob)| {
                            ob.status != OutboxStatus::Settled
                                || state.attempts[idx].state == AttemptState::Settled
                        })
                },
            ),
            Property::<Self>::sometimes(
                "outbox crash after Settle recovers cleanly on retry",
                |_, state| state.ever_crash_recovered_outbox,
            ),
            Property::<Self>::sometimes(
                "one transaction finishes what an older worker settled but did not acknowledge",
                |_, state| state.ever_finished_older_work,
            ),
            Property::<Self>::sometimes(
                "parent settles while child keeps shared concurrency permit",
                |_, state| {
                    state.ever_parent_settled_before_child
                        && state.attempts[1].state == AttemptState::Settled
                        && state.concurrency_active == 0
                },
            ),
        ]
    }
}

// ---------------------------------------------------------------------------
// Go <-> Stateright JSONL Trace Conformance Replay
// ---------------------------------------------------------------------------

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct TraceStep {
    pub scenario: String,
    pub op: String,
    #[serde(default)]
    pub attempt: String,
    #[serde(default)]
    pub parent: String,
    #[serde(default)]
    pub event_id: String,
    #[serde(default)]
    pub bound: i64,
    #[serde(default)]
    pub actual_tokens: i64,
    #[serde(default)]
    pub model_version: String,
    #[serde(default)]
    pub require_model_version: bool,
    #[serde(default)]
    pub settlement_fails: bool,
    /// The commit happened but its reply was lost. The engine reads the record
    /// again, so the step must look like any other success.
    #[serde(default)]
    pub lose_commit_reply: bool,
    #[serde(default)]
    pub advance_seconds: i64,
    pub expect_ok: bool,
    #[serde(default)]
    pub expect_allowed: bool,
    #[serde(default)]
    pub expect_reason: String,
    #[serde(default)]
    pub expect_error_kind: String,
    #[serde(default)]
    pub expect_state: String,
    #[serde(default)]
    pub expect_fence: u64,
    #[serde(default)]
    pub expect_outbox_status: String,
    pub expect_budget_held: i64,
    pub expect_budget_consumed: i64,
    pub expect_concurrency_active: i64,
    #[serde(default)]
    pub expect_parent_refs: i64,
}

#[derive(Clone, Debug)]
struct SimAttempt {
    state: AttemptState,
    bound: i64,
    actual: Option<i64>,
    fence: u64,
    concurrency_demand: i64,
    concurrency_owner: Option<String>,
    concurrency_refs: i64,
    require_model_version: bool,
    pinned_model: String,
    settled_model: Option<String>,
}

#[derive(Clone, Debug)]
struct SimOutbox {
    attempt_id: String,
    tokens: i64,
    model_version: String,
    require_model_version: bool,
    status: OutboxStatus,
    next_attempt_at: i64,
    lease_until: i64,
    attempts: u64,
}

#[derive(Clone, Debug)]
pub struct ConformanceSim {
    budget_limit: i64,
    budget_held: i64,
    budget_consumed: i64,
    concurrency_limit: i64,
    concurrency_active: i64,
    now_sec: i64,
    attempts: BTreeMap<String, SimAttempt>,
    outbox: BTreeMap<String, SimOutbox>,
}

impl ConformanceSim {
    pub fn new(budget_limit: i64, concurrency_limit: i64) -> Self {
        Self {
            budget_limit,
            budget_held: 0,
            budget_consumed: 0,
            concurrency_limit,
            concurrency_active: 0,
            now_sec: 0,
            attempts: BTreeMap::new(),
            outbox: BTreeMap::new(),
        }
    }

    fn state_str(s: AttemptState) -> &'static str {
        match s {
            AttemptState::Absent => "",
            AttemptState::Denied => "denied",
            AttemptState::Admitted => "admitted",
            AttemptState::Dispatching => "dispatching",
            AttemptState::Unknown => "unknown",
            AttemptState::Settled => "settled",
            AttemptState::Aborted => "aborted",
        }
    }

    fn outbox_str(s: OutboxStatus) -> &'static str {
        match s {
            OutboxStatus::Absent => "",
            OutboxStatus::Pending => "pending",
            OutboxStatus::Processing => "processing",
            OutboxStatus::Settled => "settled",
        }
    }

    fn release_concurrency(&mut self, attempt_id: &str) {
        let Some(a) = self.attempts.get(attempt_id).cloned() else {
            return;
        };
        if let Some(owner_id) = a.concurrency_owner {
            if let Some(owner) = self.attempts.get_mut(&owner_id) {
                owner.concurrency_refs -= 1;
                if owner.concurrency_refs == 0
                    && (owner.state == AttemptState::Settled
                        || owner.state == AttemptState::Aborted)
                {
                    self.concurrency_active -= owner.concurrency_demand;
                }
            }
        } else if a.concurrency_refs == 0 {
            self.concurrency_active -= a.concurrency_demand;
        }
    }

    fn settle_inner(
        &mut self,
        attempt_id: &str,
        tokens: i64,
        observed_model: &str,
    ) -> Result<&'static str, &'static str> {
        let Some(a) = self.attempts.get(attempt_id).cloned() else {
            return Err("not_found");
        };
        if a.fence == 0 {
            return Err("conflict");
        }
        if a.require_model_version && (a.pinned_model.is_empty() || observed_model.is_empty()) {
            return Err("model_version_missing");
        }
        if !a.pinned_model.is_empty()
            && !observed_model.is_empty()
            && a.pinned_model != observed_model
        {
            return Err("model_version_mismatch");
        }
        if a.state == AttemptState::Settled {
            if a.actual == Some(tokens) && a.settled_model.as_deref() == Some(observed_model) {
                return Ok("settled");
            }
            return Err("conflict");
        }
        if a.state != AttemptState::Dispatching && a.state != AttemptState::Unknown {
            return Err("invalid_transition");
        }
        self.budget_held -= a.bound;
        self.budget_consumed += tokens;
        self.release_concurrency(attempt_id);
        let slot = self.attempts.get_mut(attempt_id).expect("checked");
        slot.state = AttemptState::Settled;
        slot.actual = Some(tokens);
        slot.settled_model = Some(observed_model.to_string());
        Ok("settled")
    }

    /// Accepts evidence unless its attempt cannot have ended yet. The same
    /// evidence may arrive again.
    fn accept(&mut self, step: &TraceStep) -> Result<(), &'static str> {
        let a = self.attempts.get(&step.attempt).ok_or("not_found")?;
        if a.state != AttemptState::Dispatching
            && a.state != AttemptState::Unknown
            && a.state != AttemptState::Settled
        {
            return Err("invalid_transition");
        }
        let require_model_version = step.require_model_version || a.require_model_version;
        self.outbox
            .entry(step.event_id.clone())
            .or_insert(SimOutbox {
                attempt_id: step.attempt.clone(),
                tokens: step.actual_tokens,
                model_version: step.model_version.clone(),
                require_model_version,
                status: OutboxStatus::Pending,
                next_attempt_at: self.now_sec,
                lease_until: 0,
                attempts: 0,
            });
        Ok(())
    }

    fn settle_evidence(&mut self, event_id: &str) -> Result<(), &'static str> {
        let ob = self.outbox.get(event_id).cloned().ok_or("not_found")?;
        if ob.require_model_version && ob.model_version.is_empty() {
            return Err("model_version_missing");
        }
        self.settle_inner(&ob.attempt_id, ob.tokens, &ob.model_version)
            .map(|_| ())
    }

    /// Settles and acknowledges an accepted event in one transaction, or records
    /// when to try again.
    fn process(&mut self, event_id: &str, fails: bool) -> Result<(), &'static str> {
        let ob = self.outbox.get(event_id).ok_or("not_found")?;
        let waits = match ob.status {
            OutboxStatus::Settled => return Ok(()),
            OutboxStatus::Processing => ob.lease_until,
            OutboxStatus::Absent | OutboxStatus::Pending => ob.next_attempt_at,
        };
        if self.now_sec < waits {
            return Err("recovery_deferred");
        }
        let settled = if fails {
            Err("other")
        } else {
            self.settle_evidence(event_id)
        };
        let entry = self.outbox.get_mut(event_id).expect("checked");
        entry.attempts += 1;
        entry.lease_until = 0;
        if settled.is_ok() {
            entry.status = OutboxStatus::Settled;
        } else {
            entry.status = OutboxStatus::Pending;
            entry.next_attempt_at =
                self.now_sec + (1_i64 << entry.attempts.saturating_sub(1).min(9));
        }
        settled
    }

    pub fn step(&mut self, idx: usize, step: &TraceStep) -> Result<(), String> {
        let mut ok = true;
        let mut allowed = false;
        let mut reason = String::new();
        let mut err_kind = String::new();

        match step.op.as_str() {
            "reset" => {
                *self = Self::new(100, 1);
            }
            "advance_clock" => {
                self.now_sec += step.advance_seconds;
            }
            "admit" => {
                if let Some(existing) = self.attempts.get(&step.attempt) {
                    allowed = existing.state != AttemptState::Denied;
                    reason = if allowed { "allowed" } else { "denied" }.to_string();
                } else {
                    let avail = self.budget_limit - self.budget_held - self.budget_consumed;
                    if avail < step.bound {
                        allowed = false;
                        reason = "budget_exhausted".to_string();
                        self.attempts.insert(
                            step.attempt.clone(),
                            SimAttempt {
                                state: AttemptState::Denied,
                                bound: step.bound,
                                actual: None,
                                fence: 0,
                                concurrency_demand: 0,
                                concurrency_owner: None,
                                concurrency_refs: 0,
                                require_model_version: step.require_model_version,
                                pinned_model: step.model_version.clone(),
                                settled_model: None,
                            },
                        );
                    } else if !step.parent.is_empty() {
                        let parent = self
                            .attempts
                            .get(&step.parent)
                            .ok_or_else(|| format!("step {idx}: missing parent {}", step.parent))?;
                        if parent.state != AttemptState::Admitted
                            && parent.state != AttemptState::Dispatching
                        {
                            ok = false;
                            err_kind = "conflict".to_string();
                        } else if self.concurrency_active < 1
                            || self.concurrency_active > self.concurrency_limit
                        {
                            allowed = false;
                            reason = "concurrency_exhausted".to_string();
                        } else {
                            let owner_id = parent
                                .concurrency_owner
                                .clone()
                                .unwrap_or_else(|| step.parent.clone());
                            self.attempts
                                .get_mut(&owner_id)
                                .expect("owner exists")
                                .concurrency_refs += 1;
                            self.budget_held += step.bound;
                            allowed = true;
                            reason = "allowed".to_string();
                            self.attempts.insert(
                                step.attempt.clone(),
                                SimAttempt {
                                    state: AttemptState::Admitted,
                                    bound: step.bound,
                                    actual: None,
                                    fence: 0,
                                    concurrency_demand: 0,
                                    concurrency_owner: Some(owner_id),
                                    concurrency_refs: 0,
                                    require_model_version: step.require_model_version,
                                    pinned_model: step.model_version.clone(),
                                    settled_model: None,
                                },
                            );
                        }
                    } else if self.concurrency_active + 1 > self.concurrency_limit {
                        allowed = false;
                        reason = "concurrency_exhausted".to_string();
                        self.attempts.insert(
                            step.attempt.clone(),
                            SimAttempt {
                                state: AttemptState::Denied,
                                bound: step.bound,
                                actual: None,
                                fence: 0,
                                concurrency_demand: 0,
                                concurrency_owner: None,
                                concurrency_refs: 0,
                                require_model_version: step.require_model_version,
                                pinned_model: step.model_version.clone(),
                                settled_model: None,
                            },
                        );
                    } else {
                        self.concurrency_active += 1;
                        self.budget_held += step.bound;
                        allowed = true;
                        reason = "allowed".to_string();
                        self.attempts.insert(
                            step.attempt.clone(),
                            SimAttempt {
                                state: AttemptState::Admitted,
                                bound: step.bound,
                                actual: None,
                                fence: 0,
                                concurrency_demand: 1,
                                concurrency_owner: None,
                                concurrency_refs: 0,
                                require_model_version: step.require_model_version,
                                pinned_model: step.model_version.clone(),
                                settled_model: None,
                            },
                        );
                    }
                }
            }
            "claim_dispatch" => {
                let Some(a) = self.attempts.get_mut(&step.attempt) else {
                    return Err(format!("step {idx}: unknown attempt {}", step.attempt));
                };
                if a.state != AttemptState::Admitted {
                    ok = false;
                    err_kind = "dispatch_claimed".to_string();
                } else {
                    a.state = AttemptState::Dispatching;
                    a.fence = 1;
                }
            }
            "mark_unknown" => {
                let Some(a) = self.attempts.get_mut(&step.attempt) else {
                    return Err(format!("step {idx}: unknown attempt {}", step.attempt));
                };
                if a.state == AttemptState::Dispatching {
                    a.state = AttemptState::Unknown;
                } else if a.state != AttemptState::Unknown {
                    ok = false;
                    err_kind = "invalid_transition".to_string();
                }
            }
            "abort" => {
                let Some(a) = self.attempts.get(&step.attempt).cloned() else {
                    return Err(format!("step {idx}: unknown attempt {}", step.attempt));
                };
                if a.state == AttemptState::Admitted {
                    self.budget_held -= a.bound;
                    self.release_concurrency(&step.attempt);
                    self.attempts.get_mut(&step.attempt).expect("exists").state =
                        AttemptState::Aborted;
                } else if a.state != AttemptState::Aborted {
                    ok = false;
                    err_kind = "invalid_transition".to_string();
                }
            }
            "settle" => {
                match self.settle_inner(&step.attempt, step.actual_tokens, &step.model_version) {
                    Ok(r) => {
                        reason = r.to_string();
                    }
                    Err(ek) => {
                        ok = false;
                        err_kind = ek.to_string();
                    }
                }
            }
            "enqueue_terminal" => {
                if let Err(ek) = self.accept(step) {
                    ok = false;
                    err_kind = ek.to_string();
                }
            }
            "complete_terminal" => match self.accept(step) {
                // Accepted evidence is durable whether or not it could be settled.
                Ok(()) => {
                    let _ = self.process(&step.event_id, step.settlement_fails);
                }
                Err(ek) => {
                    ok = false;
                    err_kind = ek.to_string();
                }
            },
            "process_terminal" => {
                if let Err(ek) = self.process(&step.event_id, step.settlement_fails) {
                    ok = false;
                    err_kind = ek.to_string();
                }
            }
            "older_worker_settles" => {
                // Release 2.2 leases the event first. The step ends before its
                // acknowledgement.
                let lease_until = self.now_sec + 30;
                let Some(entry) = self.outbox.get_mut(&step.event_id) else {
                    return Err(format!("step {idx}: unknown event {}", step.event_id));
                };
                entry.status = OutboxStatus::Processing;
                entry.attempts += 1;
                entry.lease_until = lease_until;
                if let Err(ek) = self.settle_evidence(&step.event_id) {
                    ok = false;
                    err_kind = ek.to_string();
                }
            }
            other => return Err(format!("step {idx}: unknown op {other}")),
        }

        if ok != step.expect_ok {
            return Err(format!(
                "step {idx} ({} {}): ok={} != expect_ok={}",
                step.scenario, step.op, ok, step.expect_ok
            ));
        }
        if step.op == "admit" {
            if allowed != step.expect_allowed {
                return Err(format!(
                    "step {idx}: allowed={allowed} != expect_allowed={}",
                    step.expect_allowed
                ));
            }
            if !step.expect_reason.is_empty() && reason != step.expect_reason {
                return Err(format!(
                    "step {idx}: reason={reason} != expect_reason={}",
                    step.expect_reason
                ));
            }
        }
        if !step.expect_error_kind.is_empty() && err_kind != step.expect_error_kind {
            return Err(format!(
                "step {idx}: err_kind={err_kind} != expect_error_kind={}",
                step.expect_error_kind
            ));
        }
        if !step.expect_state.is_empty() {
            let got_state = self
                .attempts
                .get(&step.attempt)
                .map(|a| Self::state_str(a.state))
                .unwrap_or("");
            if got_state != step.expect_state {
                return Err(format!(
                    "step {idx} ({}): state={got_state} != expect_state={}",
                    step.attempt, step.expect_state
                ));
            }
        }
        if step.expect_fence > 0 {
            let got_fence = self
                .attempts
                .get(&step.attempt)
                .map(|a| a.fence)
                .unwrap_or(0);
            if got_fence != step.expect_fence {
                return Err(format!(
                    "step {idx}: fence={got_fence} != expect_fence={}",
                    step.expect_fence
                ));
            }
        }
        if !step.expect_outbox_status.is_empty() {
            let got_ob = self
                .outbox
                .get(&step.event_id)
                .map(|o| Self::outbox_str(o.status))
                .unwrap_or("");
            if got_ob != step.expect_outbox_status {
                return Err(format!(
                    "step {idx}: outbox={got_ob} != expect_outbox_status={}",
                    step.expect_outbox_status
                ));
            }
        }
        if self.budget_held != step.expect_budget_held {
            return Err(format!(
                "step {idx} ({} {}): budget_held={} != expect={}",
                step.scenario, step.op, self.budget_held, step.expect_budget_held
            ));
        }
        if self.budget_consumed != step.expect_budget_consumed {
            return Err(format!(
                "step {idx} ({} {}): budget_consumed={} != expect={}",
                step.scenario, step.op, self.budget_consumed, step.expect_budget_consumed
            ));
        }
        if self.concurrency_active != step.expect_concurrency_active {
            return Err(format!(
                "step {idx} ({} {}): concurrency_active={} != expect={}",
                step.scenario, step.op, self.concurrency_active, step.expect_concurrency_active
            ));
        }
        if !step.parent.is_empty() {
            let got_refs = self
                .attempts
                .get(&step.parent)
                .map(|a| a.concurrency_refs)
                .unwrap_or(0);
            if got_refs != step.expect_parent_refs {
                return Err(format!(
                    "step {idx}: parent_refs={got_refs} != expect={}",
                    step.expect_parent_refs
                ));
            }
        }
        Ok(())
    }
}

pub fn verify_trace_jsonl(jsonl: &str) -> Result<usize, String> {
    let mut sim = ConformanceSim::new(100, 1);
    let mut count = 0;
    for (idx, line) in jsonl.lines().enumerate() {
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        let step: TraceStep = serde_json::from_str(trimmed)
            .map_err(|e| format!("line {}: invalid JSON: {e}", idx + 1))?;
        sim.step(idx + 1, &step)?;
        count += 1;
    }
    Ok(count)
}

#[cfg(test)]
mod tests {
    use super::*;
    use stateright::Checker;

    #[test]
    fn quotaplex_model_satisfies_all_invariants_and_reachability() {
        let checker = QuotaModel.checker().spawn_bfs().join();
        checker.assert_properties();
        assert!(checker.unique_state_count() > 500);
    }

    #[test]
    fn replay_checked_in_go_conformance_trace() {
        let trace = include_str!("../traces/quotaplex_conformance.jsonl");
        let steps =
            verify_trace_jsonl(trace).expect("Go conformance trace diverged from Stateright model");
        assert!(steps >= 15);
    }
}
