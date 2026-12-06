use serde::{Deserialize, Serialize};
use stateright::{Model, Property};

pub const LENDER_LIMIT: i64 = 5;
pub const BORROWER_LIMIT: i64 = 1;
pub const PROTECTED_FLOOR: i64 = 1;
pub const MAX_LOAN_AMOUNT: i64 = 3;

/// Fixed request profiles for the two modeled loan slots: (amount, expires_at_tick).
pub const LOAN_SPECS: [(i64, u8); 2] = [(2, 1), (2, 2)];

/// Attempt slots:
/// - 0: lender attempt (bound 2)
/// - 1: borrower attempt A (bound 2, requires loaned headroom since BORROWER_LIMIT = 1)
/// - 2: borrower attempt B (bound 2, allows testing post-return / post-expiry admission)
/// - 3: lender post-reclaim attempt (bound 2)
pub const ATTEMPT_SPECS: [(BudgetRole, i64); 4] = [
    (BudgetRole::Lender, 2),
    (BudgetRole::Borrower, 2),
    (BudgetRole::Borrower, 2),
    (BudgetRole::Lender, 2),
];

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum BudgetRole {
    Lender,
    Borrower,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum LoanPhase {
    Absent,
    Open,
    ExpiredCommitted,
    Closed,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AttemptPhase {
    Absent,
    Denied,
    Admitted,
    Dispatching,
    Settled,
    Aborted,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct BudgetCounter {
    pub limit: i64,
    pub held: i64,
    pub consumed: i64,
    pub credited: i64,
    pub debited: i64,
}

impl BudgetCounter {
    fn new(limit: i64) -> Self {
        Self {
            limit,
            held: 0,
            consumed: 0,
            credited: 0,
            debited: 0,
        }
    }

    pub fn available(&self) -> i64 {
        self.limit + self.credited - self.debited - self.held - self.consumed
    }

    pub fn net_exposure(&self) -> i64 {
        self.held + self.consumed + self.debited - self.credited
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct LoanSlot {
    pub phase: LoanPhase,
    pub amount: i64,
    pub returned: i64,
    pub outstanding: i64,
    pub expires_at: u8,
}

impl LoanSlot {
    fn absent(amount: i64, expires_at: u8) -> Self {
        Self {
            phase: LoanPhase::Absent,
            amount,
            returned: 0,
            outstanding: 0,
            expires_at,
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct AttemptSlot {
    pub role: BudgetRole,
    pub phase: AttemptPhase,
    pub bound: i64,
    pub actual: Option<i64>,
}

impl AttemptSlot {
    fn new(role: BudgetRole, bound: i64) -> Self {
        Self {
            role,
            phase: AttemptPhase::Absent,
            bound,
            actual: None,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct LoanBudgetState {
    pub clock: u8,
    pub lender: BudgetCounter,
    pub borrower: BudgetCounter,
    pub loans: [LoanSlot; 2],
    pub rule_outstanding: i64,
    pub attempts: [AttemptSlot; 4],
    pub overrun_occurred: bool,
    // Violation witnesses (all must remain false):
    pub ever_return_overcredited_or_orphaned: bool,
    pub ever_admitted_with_expired_available_loan: bool,
    pub ever_violated_protected_floor: bool,
    // Reachability witnesses (must become true in at least one reachable state):
    pub ever_loan_granted: bool,
    pub ever_borrower_settled_using_loan: bool,
    pub ever_unused_loan_returned: bool,
    pub ever_lender_reclaimed_and_admitted: bool,
    pub ever_blocked_by_expiry_reconciliation: bool,
    pub ever_late_abort_reconciled: bool,
    pub ever_overrun_safe_return: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum LoanBudgetAction {
    GrantLoan(usize),
    ReturnUnusedLoan(usize),
    Admit(usize),
    ClaimDispatch(usize),
    Settle { idx: usize, actual: i64 },
    Abort(usize),
    AdvanceClock,
}

#[derive(Clone, Debug, Default)]
pub struct LoanBudgetModel;

impl LoanBudgetModel {
    fn has_expired_outstanding_loan(state: &LoanBudgetState) -> bool {
        state.loans.iter().any(|l| {
            (l.phase == LoanPhase::Open || l.phase == LoanPhase::ExpiredCommitted)
                && l.outstanding > 0
                && state.clock >= l.expires_at
        })
    }
}

impl Model for LoanBudgetModel {
    type State = LoanBudgetState;
    type Action = LoanBudgetAction;

    fn init_states(&self) -> Vec<Self::State> {
        vec![LoanBudgetState {
            clock: 0,
            lender: BudgetCounter::new(LENDER_LIMIT),
            borrower: BudgetCounter::new(BORROWER_LIMIT),
            loans: [
                LoanSlot::absent(LOAN_SPECS[0].0, LOAN_SPECS[0].1),
                LoanSlot::absent(LOAN_SPECS[1].0, LOAN_SPECS[1].1),
            ],
            rule_outstanding: 0,
            attempts: [
                AttemptSlot::new(ATTEMPT_SPECS[0].0, ATTEMPT_SPECS[0].1),
                AttemptSlot::new(ATTEMPT_SPECS[1].0, ATTEMPT_SPECS[1].1),
                AttemptSlot::new(ATTEMPT_SPECS[2].0, ATTEMPT_SPECS[2].1),
                AttemptSlot::new(ATTEMPT_SPECS[3].0, ATTEMPT_SPECS[3].1),
            ],
            overrun_occurred: false,
            ever_return_overcredited_or_orphaned: false,
            ever_admitted_with_expired_available_loan: false,
            ever_violated_protected_floor: false,
            ever_loan_granted: false,
            ever_borrower_settled_using_loan: false,
            ever_unused_loan_returned: false,
            ever_lender_reclaimed_and_admitted: false,
            ever_blocked_by_expiry_reconciliation: false,
            ever_late_abort_reconciled: false,
            ever_overrun_safe_return: false,
        }]
    }

    fn actions(&self, state: &Self::State, actions: &mut Vec<Self::Action>) {
        if state.clock < 2 {
            actions.push(LoanBudgetAction::AdvanceClock);
        }
        for (idx, loan) in state.loans.iter().enumerate() {
            if loan.phase == LoanPhase::Absent {
                actions.push(LoanBudgetAction::GrantLoan(idx));
            }
            if loan.phase == LoanPhase::Open || loan.phase == LoanPhase::ExpiredCommitted {
                actions.push(LoanBudgetAction::ReturnUnusedLoan(idx));
            }
        }
        for (idx, attempt) in state.attempts.iter().enumerate() {
            match attempt.phase {
                AttemptPhase::Absent => {
                    actions.push(LoanBudgetAction::Admit(idx));
                }
                AttemptPhase::Admitted => {
                    actions.push(LoanBudgetAction::ClaimDispatch(idx));
                    actions.push(LoanBudgetAction::Abort(idx));
                }
                AttemptPhase::Dispatching => {
                    actions.push(LoanBudgetAction::Settle { idx, actual: 1 });
                    actions.push(LoanBudgetAction::Settle { idx, actual: 2 });
                    if attempt.role == BudgetRole::Borrower && idx == 1 {
                        // Model one bounded overrun scenario on borrower attempt 1.
                        actions.push(LoanBudgetAction::Settle { idx, actual: 3 });
                    }
                }
                AttemptPhase::Denied | AttemptPhase::Settled | AttemptPhase::Aborted => {}
            }
        }
    }

    fn next_state(&self, state: &Self::State, action: Self::Action) -> Option<Self::State> {
        let mut next = state.clone();
        match action {
            LoanBudgetAction::AdvanceClock => {
                if next.clock >= 2 {
                    return None;
                }
                next.clock += 1;
            }
            LoanBudgetAction::GrantLoan(idx) => {
                let loan = next.loans[idx];
                if loan.phase != LoanPhase::Absent {
                    return None;
                }
                // Check expiry: Request.ExpiresAt must be strictly after now.
                if next.clock >= loan.expires_at {
                    return None;
                }
                // Check rule MaxAmount.
                if loan.amount > MAX_LOAN_AMOUNT
                    || next.rule_outstanding + loan.amount > MAX_LOAN_AMOUNT
                {
                    return None;
                }
                // Lendable capacity excludes borrower.credited and reserves PROTECTED_FLOOR.
                let lendable = next.lender.limit
                    - next.lender.held
                    - next.lender.consumed
                    - next.lender.debited
                    - PROTECTED_FLOOR;
                if lendable < loan.amount {
                    return None;
                }
                next.lender.debited += loan.amount;
                next.borrower.credited += loan.amount;
                next.rule_outstanding += loan.amount;
                next.loans[idx] = LoanSlot {
                    phase: LoanPhase::Open,
                    amount: loan.amount,
                    returned: 0,
                    outstanding: loan.amount,
                    expires_at: loan.expires_at,
                };
                next.ever_loan_granted = true;

                let lender_remaining = next.lender.limit
                    - next.lender.held
                    - next.lender.consumed
                    - next.lender.debited;
                if lender_remaining < PROTECTED_FLOOR {
                    next.ever_violated_protected_floor = true;
                }
            }
            LoanBudgetAction::ReturnUnusedLoan(idx) => {
                let mut loan = next.loans[idx];
                if loan.phase != LoanPhase::Open && loan.phase != LoanPhase::ExpiredCommitted {
                    return None;
                }
                if loan.outstanding == 0 {
                    return Some(next);
                }
                let available = next.borrower.available();
                let return_amount = available.max(0).min(loan.outstanding);
                if return_amount > next.borrower.credited || return_amount > next.lender.debited {
                    next.ever_return_overcredited_or_orphaned = true;
                    return Some(next);
                }
                loan.returned += return_amount;
                loan.outstanding -= return_amount;
                if loan.outstanding == 0 {
                    loan.phase = LoanPhase::Closed;
                } else if next.clock >= loan.expires_at {
                    loan.phase = LoanPhase::ExpiredCommitted;
                }
                next.borrower.credited -= return_amount;
                next.lender.debited -= return_amount;
                next.rule_outstanding -= return_amount;
                next.loans[idx] = loan;

                let sum_outstanding: i64 = next.loans.iter().map(|l| l.outstanding).sum();
                if next.lender.debited < 0
                    || next.borrower.credited < 0
                    || next.borrower.credited != sum_outstanding
                    || next.lender.debited != sum_outstanding
                {
                    next.ever_return_overcredited_or_orphaned = true;
                }

                if return_amount > 0 && next.ever_borrower_settled_using_loan {
                    next.ever_unused_loan_returned = true;
                }
                if return_amount == 0 && next.overrun_occurred && next.borrower.available() <= 0 {
                    next.ever_overrun_safe_return = true;
                }
                if loan.phase == LoanPhase::Closed && next.ever_blocked_by_expiry_reconciliation {
                    next.ever_late_abort_reconciled = true;
                }
            }
            LoanBudgetAction::Admit(idx) => {
                let attempt = next.attempts[idx];
                if attempt.phase != AttemptPhase::Absent {
                    return None;
                }
                match attempt.role {
                    BudgetRole::Lender => {
                        let available = next.lender.available();
                        if available < attempt.bound {
                            next.attempts[idx].phase = AttemptPhase::Denied;
                        } else {
                            next.lender.held += attempt.bound;
                            next.attempts[idx].phase = AttemptPhase::Admitted;
                            let total_returned: i64 = next.loans.iter().map(|l| l.returned).sum();
                            if next.ever_unused_loan_returned
                                && next.lender.net_exposure() + total_returned > next.lender.limit
                            {
                                next.ever_lender_reclaimed_and_admitted = true;
                            }
                        }
                    }
                    BudgetRole::Borrower => {
                        let available = next.borrower.available();
                        if next.borrower.credited > 0
                            && available > 0
                            && Self::has_expired_outstanding_loan(&next)
                        {
                            next.attempts[idx].phase = AttemptPhase::Denied;
                            next.ever_blocked_by_expiry_reconciliation = true;
                            return Some(next);
                        }
                        if available < attempt.bound {
                            next.attempts[idx].phase = AttemptPhase::Denied;
                        } else {
                            if next.borrower.credited > 0
                                && available > 0
                                && Self::has_expired_outstanding_loan(&next)
                            {
                                next.ever_admitted_with_expired_available_loan = true;
                            }
                            next.borrower.held += attempt.bound;
                            next.attempts[idx].phase = AttemptPhase::Admitted;
                        }
                    }
                }
            }
            LoanBudgetAction::ClaimDispatch(idx) => {
                if next.attempts[idx].phase != AttemptPhase::Admitted {
                    return None;
                }
                next.attempts[idx].phase = AttemptPhase::Dispatching;
            }
            LoanBudgetAction::Settle { idx, actual } => {
                let attempt = next.attempts[idx];
                if attempt.phase != AttemptPhase::Dispatching {
                    return None;
                }
                if actual > attempt.bound {
                    next.overrun_occurred = true;
                }
                match attempt.role {
                    BudgetRole::Lender => {
                        next.lender.held -= attempt.bound;
                        next.lender.consumed += actual;
                    }
                    BudgetRole::Borrower => {
                        next.borrower.held -= attempt.bound;
                        next.borrower.consumed += actual;
                        if next.borrower.consumed > next.borrower.limit
                            && next.borrower.credited > 0
                        {
                            next.ever_borrower_settled_using_loan = true;
                        }
                    }
                }
                next.attempts[idx].phase = AttemptPhase::Settled;
                next.attempts[idx].actual = Some(actual);
            }
            LoanBudgetAction::Abort(idx) => {
                let attempt = next.attempts[idx];
                if attempt.phase != AttemptPhase::Admitted {
                    return None;
                }
                match attempt.role {
                    BudgetRole::Lender => {
                        next.lender.held -= attempt.bound;
                    }
                    BudgetRole::Borrower => {
                        next.borrower.held -= attempt.bound;
                    }
                }
                next.attempts[idx].phase = AttemptPhase::Aborted;
            }
        }
        Some(next)
    }

    fn properties(&self) -> Vec<Property<Self>> {
        vec![
            Property::<Self>::always("lender and borrower conservation", |_, s| {
                let total_allocated = s.lender.limit + s.borrower.limit;
                let total_accounted = s.lender.available()
                    + s.borrower.available()
                    + s.lender.held
                    + s.lender.consumed
                    + s.borrower.held
                    + s.borrower.consumed;
                let bounded_ok = if s.overrun_occurred {
                    s.lender.net_exposure() <= s.lender.limit
                } else {
                    s.lender.net_exposure() <= s.lender.limit
                        && s.borrower.net_exposure() <= s.borrower.limit
                        && s.lender.held + s.lender.consumed + s.borrower.held + s.borrower.consumed
                            <= total_allocated
                };
                let sum_outstanding: i64 = s.loans.iter().map(|l| l.outstanding).sum();
                total_accounted == total_allocated
                    && bounded_ok
                    && s.lender.debited == s.borrower.credited
                    && s.lender.debited == sum_outstanding
                    && s.rule_outstanding == sum_outstanding
                    && s.rule_outstanding <= MAX_LOAN_AMOUNT
            }),
            Property::<Self>::always(
                "no negative held, consumed, credited, debited, or outstanding",
                |_, s| {
                    s.lender.held >= 0
                        && s.lender.consumed >= 0
                        && s.lender.debited >= 0
                        && s.lender.credited == 0
                        && s.borrower.held >= 0
                        && s.borrower.consumed >= 0
                        && s.borrower.credited >= 0
                        && s.borrower.debited == 0
                        && s.loans
                            .iter()
                            .all(|l| l.returned >= 0 && l.outstanding >= 0)
                },
            ),
            Property::<Self>::always(
                "loan returned plus outstanding equals amount and phase matches",
                |_, s| {
                    s.loans.iter().all(|l| match l.phase {
                        LoanPhase::Absent => l.returned == 0 && l.outstanding == 0,
                        LoanPhase::Open | LoanPhase::ExpiredCommitted => {
                            l.returned + l.outstanding == l.amount && l.outstanding > 0
                        }
                        LoanPhase::Closed => l.returned == l.amount && l.outstanding == 0,
                    })
                },
            ),
            Property::<Self>::always(
                "return never over-credits lender or orphans borrower",
                |_, s| !s.ever_return_overcredited_or_orphaned,
            ),
            Property::<Self>::always("lender protected floor respected on grant", |_, s| {
                !s.ever_violated_protected_floor
            }),
            Property::<Self>::always(
                "expired loan requires reconciliation before admission",
                |_, s| !s.ever_admitted_with_expired_available_loan,
            ),
            Property::<Self>::sometimes(
                "loan -> borrower admits & settles -> unused returned -> lender reclaims headroom",
                |_, s| {
                    s.ever_loan_granted
                        && s.ever_borrower_settled_using_loan
                        && s.ever_unused_loan_returned
                        && s.ever_lender_reclaimed_and_admitted
                },
            ),
            Property::<Self>::sometimes(
                "expired loan late abort blocked until reconciled",
                |_, s| s.ever_late_abort_reconciled,
            ),
            Property::<Self>::sometimes(
                "overrun settlement leaves return safe with zero recall",
                |_, s| s.ever_overrun_safe_return,
            ),
        ]
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use stateright::Checker;

    #[test]
    fn quotaplex_loans_satisfies_conservation_and_reachability() {
        let checker = LoanBudgetModel.checker().spawn_bfs().join();
        checker.assert_properties();
        assert!(
            checker.unique_state_count() > 100,
            "expected non-trivial state space, got {}",
            checker.unique_state_count()
        );
    }
}
