use std::collections::BTreeMap;
use std::fmt;

use serde::{Deserialize, Serialize};
use stateright::semantics::{ConsistencyTester, LinearizabilityTester, SequentialSpec};

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Ord, PartialOrd, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AccountRole {
    Lender,
    Borrower,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ErrorKind {
    NotFound,
    Conflict,
    Denied,
    DispatchClaimed,
    InvalidTransition,
    TransactionLimit,
    Other,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AttemptLifecycle {
    Denied,
    Admitted,
    Dispatching,
    Settled,
    Aborted,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum LoanLifecycle {
    Open,
    ExpiredCommitted,
    Closed,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct QuotaSpecConfig {
    pub scenario: String,
    pub lender_limit: i64,
    pub borrower_limit: i64,
    pub protected_floor: i64,
    pub loan_max_amount: i64,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum QuotaOp {
    Admit {
        attempt_id: String,
        account: AccountRole,
        bound: i64,
    },
    ClaimDispatch {
        attempt_id: String,
    },
    Settle {
        attempt_id: String,
        event_id: String,
        fence: u64,
        actual_tokens: i64,
    },
    Abort {
        attempt_id: String,
    },
    GrantLoan {
        loan_id: String,
        amount: i64,
    },
    ReturnUnusedLoan {
        loan_id: String,
    },
    BudgetBalance {
        account: AccountRole,
    },
}

#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum QuotaRet {
    Admit {
        ok: bool,
        #[serde(default)]
        allowed: bool,
        #[serde(default)]
        state: Option<AttemptLifecycle>,
        #[serde(default)]
        reason: Option<String>,
        #[serde(default)]
        error: Option<ErrorKind>,
    },
    ClaimDispatch {
        ok: bool,
        #[serde(default)]
        fence: u64,
        #[serde(default)]
        error: Option<ErrorKind>,
    },
    Settle {
        ok: bool,
        #[serde(default)]
        allowed: bool,
        #[serde(default)]
        state: Option<AttemptLifecycle>,
        #[serde(default)]
        reason: Option<String>,
        #[serde(default)]
        error: Option<ErrorKind>,
    },
    Abort {
        ok: bool,
        #[serde(default)]
        error: Option<ErrorKind>,
    },
    GrantLoan {
        ok: bool,
        #[serde(default)]
        amount: i64,
        #[serde(default)]
        returned: i64,
        #[serde(default)]
        outstanding: i64,
        #[serde(default)]
        state: Option<LoanLifecycle>,
        #[serde(default)]
        error: Option<ErrorKind>,
    },
    ReturnUnusedLoan {
        ok: bool,
        #[serde(default)]
        amount: i64,
        #[serde(default)]
        returned: i64,
        #[serde(default)]
        outstanding: i64,
        #[serde(default)]
        state: Option<LoanLifecycle>,
        #[serde(default)]
        error: Option<ErrorKind>,
    },
    BudgetBalance {
        ok: bool,
        #[serde(default)]
        limit: i64,
        #[serde(default)]
        held: i64,
        #[serde(default)]
        consumed: i64,
        #[serde(default)]
        credited: i64,
        #[serde(default)]
        debited: i64,
        #[serde(default)]
        available: i64,
        #[serde(default)]
        error: Option<ErrorKind>,
    },
}

#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum HistoryEvent {
    Config(QuotaSpecConfig),
    Invoke {
        seq: u64,
        thread_id: u64,
        op: QuotaOp,
    },
    Return {
        seq: u64,
        thread_id: u64,
        ret: QuotaRet,
    },
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct BudgetSlot {
    initialized: bool,
    limit: i64,
    held: i64,
    consumed: i64,
    credited: i64,
    debited: i64,
}

impl BudgetSlot {
    fn new(limit: i64) -> Self {
        Self {
            initialized: false,
            limit,
            held: 0,
            consumed: 0,
            credited: 0,
            debited: 0,
        }
    }

    fn available(&self) -> i64 {
        self.limit + self.credited - self.debited - self.held - self.consumed
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct AttemptRecord {
    account: AccountRole,
    bound: i64,
    allowed: bool,
    state: AttemptLifecycle,
    reason: String,
    fence: u64,
    settled_tokens: Option<i64>,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct LoanRecord {
    amount: i64,
    returned: i64,
    outstanding: i64,
    state: LoanLifecycle,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct UsageEventRecord {
    attempt_id: String,
    fence: u64,
    actual_tokens: i64,
}

/// Sequential reference specification for QuotaPlex multi-operation concurrency
/// (Admit, ClaimDispatch, Settle, Abort, GrantLoan, ReturnUnusedLoan, BudgetBalance).
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct QuotaSpec {
    config: QuotaSpecConfig,
    lender: BudgetSlot,
    borrower: BudgetSlot,
    attempts: BTreeMap<String, AttemptRecord>,
    loans: BTreeMap<String, LoanRecord>,
    rule_outstanding: i64,
    usage_events: BTreeMap<String, UsageEventRecord>,
}

impl QuotaSpec {
    pub fn new(config: QuotaSpecConfig) -> Self {
        let lender = BudgetSlot::new(config.lender_limit);
        let borrower = BudgetSlot::new(config.borrower_limit);
        Self {
            config,
            lender,
            borrower,
            attempts: BTreeMap::new(),
            loans: BTreeMap::new(),
            rule_outstanding: 0,
            usage_events: BTreeMap::new(),
        }
    }

    fn budget(&self, role: AccountRole) -> &BudgetSlot {
        match role {
            AccountRole::Lender => &self.lender,
            AccountRole::Borrower => &self.borrower,
        }
    }

    fn budget_mut(&mut self, role: AccountRole) -> &mut BudgetSlot {
        match role {
            AccountRole::Lender => &mut self.lender,
            AccountRole::Borrower => &mut self.borrower,
        }
    }
}

impl SequentialSpec for QuotaSpec {
    type Op = QuotaOp;
    type Ret = QuotaRet;

    fn invoke(&mut self, op: &Self::Op) -> Self::Ret {
        match op {
            QuotaOp::Admit {
                attempt_id,
                account,
                bound,
            } => {
                if *bound <= 0 {
                    return QuotaRet::Admit {
                        ok: false,
                        allowed: false,
                        state: None,
                        reason: None,
                        error: Some(ErrorKind::Other),
                    };
                }
                if let Some(existing) = self.attempts.get(attempt_id) {
                    if existing.account != *account || existing.bound != *bound {
                        return QuotaRet::Admit {
                            ok: false,
                            allowed: false,
                            state: None,
                            reason: None,
                            error: Some(ErrorKind::Conflict),
                        };
                    }
                    return QuotaRet::Admit {
                        ok: true,
                        allowed: existing.allowed,
                        state: Some(existing.state),
                        reason: Some(existing.reason.clone()),
                        error: None,
                    };
                }
                let avail = self.budget(*account).available();
                if avail < *bound {
                    self.attempts.insert(
                        attempt_id.clone(),
                        AttemptRecord {
                            account: *account,
                            bound: *bound,
                            allowed: false,
                            state: AttemptLifecycle::Denied,
                            reason: "budget_exhausted".to_string(),
                            fence: 0,
                            settled_tokens: None,
                        },
                    );
                    return QuotaRet::Admit {
                        ok: true,
                        allowed: false,
                        state: Some(AttemptLifecycle::Denied),
                        reason: Some("budget_exhausted".to_string()),
                        error: None,
                    };
                }
                {
                    let b = self.budget_mut(*account);
                    b.held += *bound;
                    b.initialized = true;
                }
                self.attempts.insert(
                    attempt_id.clone(),
                    AttemptRecord {
                        account: *account,
                        bound: *bound,
                        allowed: true,
                        state: AttemptLifecycle::Admitted,
                        reason: "allowed".to_string(),
                        fence: 0,
                        settled_tokens: None,
                    },
                );
                QuotaRet::Admit {
                    ok: true,
                    allowed: true,
                    state: Some(AttemptLifecycle::Admitted),
                    reason: Some("allowed".to_string()),
                    error: None,
                }
            }
            QuotaOp::ClaimDispatch { attempt_id } => {
                let Some(rec) = self.attempts.get_mut(attempt_id) else {
                    return QuotaRet::ClaimDispatch {
                        ok: false,
                        fence: 0,
                        error: Some(ErrorKind::NotFound),
                    };
                };
                if !rec.allowed || rec.state != AttemptLifecycle::Admitted {
                    return QuotaRet::ClaimDispatch {
                        ok: false,
                        fence: 0,
                        error: Some(ErrorKind::DispatchClaimed),
                    };
                }
                rec.fence = 1;
                rec.state = AttemptLifecycle::Dispatching;
                QuotaRet::ClaimDispatch {
                    ok: true,
                    fence: 1,
                    error: None,
                }
            }
            QuotaOp::Settle {
                attempt_id,
                event_id,
                fence,
                actual_tokens,
            } => {
                if *fence == 0 || *actual_tokens < 0 {
                    return QuotaRet::Settle {
                        ok: false,
                        allowed: false,
                        state: None,
                        reason: None,
                        error: Some(ErrorKind::Other),
                    };
                }
                let Some(rec_snap) = self.attempts.get(attempt_id).cloned() else {
                    return QuotaRet::Settle {
                        ok: false,
                        allowed: false,
                        state: None,
                        reason: None,
                        error: Some(ErrorKind::NotFound),
                    };
                };
                if rec_snap.fence != *fence {
                    return QuotaRet::Settle {
                        ok: false,
                        allowed: false,
                        state: None,
                        reason: None,
                        error: Some(ErrorKind::Conflict),
                    };
                }
                if let Some(ev) = self.usage_events.get(event_id) {
                    if ev.attempt_id != *attempt_id
                        || ev.fence != *fence
                        || ev.actual_tokens != *actual_tokens
                        || rec_snap.state != AttemptLifecycle::Settled
                        || rec_snap.settled_tokens != Some(*actual_tokens)
                    {
                        return QuotaRet::Settle {
                            ok: false,
                            allowed: false,
                            state: None,
                            reason: None,
                            error: Some(ErrorKind::Conflict),
                        };
                    }
                    return QuotaRet::Settle {
                        ok: true,
                        allowed: true,
                        state: Some(AttemptLifecycle::Settled),
                        reason: Some(rec_snap.reason),
                        error: None,
                    };
                }
                if rec_snap.state == AttemptLifecycle::Settled {
                    if rec_snap.settled_tokens != Some(*actual_tokens) {
                        return QuotaRet::Settle {
                            ok: false,
                            allowed: false,
                            state: None,
                            reason: None,
                            error: Some(ErrorKind::Conflict),
                        };
                    }
                    self.usage_events.insert(
                        event_id.clone(),
                        UsageEventRecord {
                            attempt_id: attempt_id.clone(),
                            fence: *fence,
                            actual_tokens: *actual_tokens,
                        },
                    );
                    return QuotaRet::Settle {
                        ok: true,
                        allowed: true,
                        state: Some(AttemptLifecycle::Settled),
                        reason: Some(rec_snap.reason),
                        error: None,
                    };
                }
                if rec_snap.state != AttemptLifecycle::Dispatching {
                    return QuotaRet::Settle {
                        ok: false,
                        allowed: false,
                        state: None,
                        reason: None,
                        error: Some(ErrorKind::InvalidTransition),
                    };
                }
                {
                    let b = self.budget_mut(rec_snap.account);
                    b.held -= rec_snap.bound;
                    b.consumed += *actual_tokens;
                }
                let reason = if *actual_tokens > rec_snap.bound {
                    "settled_overrun".to_string()
                } else {
                    "settled".to_string()
                };
                if let Some(rec) = self.attempts.get_mut(attempt_id) {
                    rec.state = AttemptLifecycle::Settled;
                    rec.reason = reason.clone();
                    rec.settled_tokens = Some(*actual_tokens);
                }
                self.usage_events.insert(
                    event_id.clone(),
                    UsageEventRecord {
                        attempt_id: attempt_id.clone(),
                        fence: *fence,
                        actual_tokens: *actual_tokens,
                    },
                );
                QuotaRet::Settle {
                    ok: true,
                    allowed: true,
                    state: Some(AttemptLifecycle::Settled),
                    reason: Some(reason),
                    error: None,
                }
            }
            QuotaOp::Abort { attempt_id } => {
                let Some(rec_snap) = self.attempts.get(attempt_id).cloned() else {
                    return QuotaRet::Abort {
                        ok: false,
                        error: Some(ErrorKind::NotFound),
                    };
                };
                if rec_snap.state == AttemptLifecycle::Aborted {
                    return QuotaRet::Abort {
                        ok: true,
                        error: None,
                    };
                }
                if rec_snap.state != AttemptLifecycle::Admitted || !rec_snap.allowed {
                    return QuotaRet::Abort {
                        ok: false,
                        error: Some(ErrorKind::InvalidTransition),
                    };
                }
                self.budget_mut(rec_snap.account).held -= rec_snap.bound;
                if let Some(rec) = self.attempts.get_mut(attempt_id) {
                    rec.state = AttemptLifecycle::Aborted;
                    rec.reason = "aborted".to_string();
                }
                QuotaRet::Abort {
                    ok: true,
                    error: None,
                }
            }
            QuotaOp::GrantLoan { loan_id, amount } => {
                if let Some(existing) = self.loans.get(loan_id) {
                    if existing.amount != *amount {
                        return QuotaRet::GrantLoan {
                            ok: false,
                            amount: 0,
                            returned: 0,
                            outstanding: 0,
                            state: None,
                            error: Some(ErrorKind::Conflict),
                        };
                    }
                    return QuotaRet::GrantLoan {
                        ok: true,
                        amount: existing.amount,
                        returned: existing.returned,
                        outstanding: existing.outstanding,
                        state: Some(existing.state),
                        error: None,
                    };
                }
                if *amount <= 0 || *amount > self.config.loan_max_amount {
                    return QuotaRet::GrantLoan {
                        ok: false,
                        amount: 0,
                        returned: 0,
                        outstanding: 0,
                        state: None,
                        error: Some(ErrorKind::Denied),
                    };
                }
                let lendable = self.lender.limit
                    - self.lender.held
                    - self.lender.consumed
                    - self.lender.debited
                    - self.config.protected_floor;
                if lendable < *amount {
                    return QuotaRet::GrantLoan {
                        ok: false,
                        amount: 0,
                        returned: 0,
                        outstanding: 0,
                        state: None,
                        error: Some(ErrorKind::Denied),
                    };
                }
                let active_loans = self.loans.values().filter(|l| l.outstanding > 0).count();
                if active_loans >= 8 {
                    return QuotaRet::GrantLoan {
                        ok: false,
                        amount: 0,
                        returned: 0,
                        outstanding: 0,
                        state: None,
                        error: Some(ErrorKind::TransactionLimit),
                    };
                }
                if self.rule_outstanding + *amount > self.config.loan_max_amount {
                    return QuotaRet::GrantLoan {
                        ok: false,
                        amount: 0,
                        returned: 0,
                        outstanding: 0,
                        state: None,
                        error: Some(ErrorKind::Denied),
                    };
                }
                self.lender.debited += *amount;
                self.lender.initialized = true;
                self.borrower.credited += *amount;
                self.borrower.initialized = true;
                self.rule_outstanding += *amount;
                self.loans.insert(
                    loan_id.clone(),
                    LoanRecord {
                        amount: *amount,
                        returned: 0,
                        outstanding: *amount,
                        state: LoanLifecycle::Open,
                    },
                );
                QuotaRet::GrantLoan {
                    ok: true,
                    amount: *amount,
                    returned: 0,
                    outstanding: *amount,
                    state: Some(LoanLifecycle::Open),
                    error: None,
                }
            }
            QuotaOp::ReturnUnusedLoan { loan_id } => {
                let Some(existing) = self.loans.get(loan_id).cloned() else {
                    return QuotaRet::ReturnUnusedLoan {
                        ok: false,
                        amount: 0,
                        returned: 0,
                        outstanding: 0,
                        state: None,
                        error: Some(ErrorKind::NotFound),
                    };
                };
                if existing.outstanding == 0 {
                    return QuotaRet::ReturnUnusedLoan {
                        ok: true,
                        amount: existing.amount,
                        returned: existing.returned,
                        outstanding: 0,
                        state: Some(LoanLifecycle::Closed),
                        error: None,
                    };
                }
                let avail = self.borrower.available();
                let ret_amt = avail.max(0).min(existing.outstanding);
                let mut updated = existing;
                updated.returned += ret_amt;
                updated.outstanding -= ret_amt;
                if updated.outstanding == 0 {
                    updated.state = LoanLifecycle::Closed;
                }
                self.borrower.credited -= ret_amt;
                self.lender.debited -= ret_amt;
                self.rule_outstanding -= ret_amt;
                self.loans.insert(loan_id.clone(), updated.clone());
                QuotaRet::ReturnUnusedLoan {
                    ok: true,
                    amount: updated.amount,
                    returned: updated.returned,
                    outstanding: updated.outstanding,
                    state: Some(updated.state),
                    error: None,
                }
            }
            QuotaOp::BudgetBalance { account } => {
                let b = self.budget(*account);
                if !b.initialized {
                    return QuotaRet::BudgetBalance {
                        ok: false,
                        limit: 0,
                        held: 0,
                        consumed: 0,
                        credited: 0,
                        debited: 0,
                        available: 0,
                        error: Some(ErrorKind::NotFound),
                    };
                }
                QuotaRet::BudgetBalance {
                    ok: true,
                    limit: b.limit,
                    held: b.held,
                    consumed: b.consumed,
                    credited: b.credited,
                    debited: b.debited,
                    available: b.available(),
                    error: None,
                }
            }
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct LinearizabilityReport {
    pub scenarios: usize,
    pub total_operations: usize,
    pub scenario_names: Vec<String>,
}

impl fmt::Display for LinearizabilityReport {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            f,
            "verified {} linearizable scenario(s) ({} total operations: {})",
            self.scenarios,
            self.total_operations,
            self.scenario_names.join(", ")
        )
    }
}

/// Verifies a recorded JSONL history of QuotaPlex invoke/return events using
/// `stateright::semantics::LinearizabilityTester`.
pub fn verify_linearizability_jsonl(jsonl: &str) -> Result<LinearizabilityReport, String> {
    let mut current: Option<(String, LinearizabilityTester<u64, QuotaSpec>)> = None;
    let mut scenarios = 0usize;
    let mut total_operations = 0usize;
    let mut scenario_names = Vec::new();

    let flush_current = |cur: &mut Option<(String, LinearizabilityTester<u64, QuotaSpec>)>,
                         scenarios: &mut usize,
                         total_operations: &mut usize,
                         scenario_names: &mut Vec<String>|
     -> Result<(), String> {
        if let Some((name, tester)) = cur.take() {
            let count = tester.len();
            if count == 0 {
                return Err(format!("scenario {name} has zero recorded operations"));
            }
            if !tester.is_consistent() {
                return Err(format!(
                    "history for scenario {name} ({count} ops) is NOT linearizable with QuotaSpec"
                ));
            }
            *scenarios += 1;
            *total_operations += count;
            scenario_names.push(name);
        }
        Ok(())
    };

    for (line_no, raw_line) in jsonl.lines().enumerate() {
        let line = raw_line.trim();
        if line.is_empty() {
            continue;
        }
        let event: HistoryEvent = serde_json::from_str(line)
            .map_err(|e| format!("line {}: invalid JSONL history event: {e}", line_no + 1))?;
        match event {
            HistoryEvent::Config(cfg) => {
                flush_current(
                    &mut current,
                    &mut scenarios,
                    &mut total_operations,
                    &mut scenario_names,
                )?;
                let name = cfg.scenario.clone();
                current = Some((name, LinearizabilityTester::new(QuotaSpec::new(cfg))));
            }
            HistoryEvent::Invoke { thread_id, op, .. } => {
                let Some((_, tester)) = current.as_mut() else {
                    return Err(format!(
                        "line {}: invoke appeared before config header",
                        line_no + 1
                    ));
                };
                tester
                    .on_invoke(thread_id, op)
                    .map_err(|e| format!("line {}: {e}", line_no + 1))?;
            }
            HistoryEvent::Return { thread_id, ret, .. } => {
                let Some((_, tester)) = current.as_mut() else {
                    return Err(format!(
                        "line {}: return appeared before config header",
                        line_no + 1
                    ));
                };
                tester
                    .on_return(thread_id, ret)
                    .map_err(|e| format!("line {}: {e}", line_no + 1))?;
            }
        }
    }

    flush_current(
        &mut current,
        &mut scenarios,
        &mut total_operations,
        &mut scenario_names,
    )?;

    if scenarios == 0 {
        return Err("linearizability history contained no scenarios".to_string());
    }

    Ok(LinearizabilityReport {
        scenarios,
        total_operations,
        scenario_names,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn test_config() -> QuotaSpecConfig {
        QuotaSpecConfig {
            scenario: "unit".to_string(),
            lender_limit: 10,
            borrower_limit: 2,
            protected_floor: 2,
            loan_max_amount: 6,
        }
    }

    #[test]
    fn linearizability_accepts_concurrent_valid_interleavings() -> Result<(), String> {
        let mut tester = LinearizabilityTester::new(QuotaSpec::new(test_config()));
        // Thread 1 grants loan of 4; Thread 2 concurrently reads lender balance and admits borrower.
        tester.on_invoke(
            1,
            QuotaOp::GrantLoan {
                loan_id: "l1".into(),
                amount: 4,
            },
        )?;
        tester.on_invoke(
            2,
            QuotaOp::Admit {
                attempt_id: "b1".into(),
                account: AccountRole::Borrower,
                bound: 5,
            },
        )?;
        tester.on_return(
            1,
            QuotaRet::GrantLoan {
                ok: true,
                amount: 4,
                returned: 0,
                outstanding: 4,
                state: Some(LoanLifecycle::Open),
                error: None,
            },
        )?;
        // Borrower admit of 5 succeeds ONLY if serialized after GrantLoan(4).
        tester.on_return(
            2,
            QuotaRet::Admit {
                ok: true,
                allowed: true,
                state: Some(AttemptLifecycle::Admitted),
                reason: Some("allowed".into()),
                error: None,
            },
        )?;
        // Two threads race ClaimDispatch on b1: only one can win.
        tester.on_invoke(
            1,
            QuotaOp::ClaimDispatch {
                attempt_id: "b1".into(),
            },
        )?;
        tester.on_invoke(
            2,
            QuotaOp::ClaimDispatch {
                attempt_id: "b1".into(),
            },
        )?;
        tester.on_return(
            2,
            QuotaRet::ClaimDispatch {
                ok: true,
                fence: 1,
                error: None,
            },
        )?;
        tester.on_return(
            1,
            QuotaRet::ClaimDispatch {
                ok: false,
                fence: 0,
                error: Some(ErrorKind::DispatchClaimed),
            },
        )?;

        assert!(tester.is_consistent());
        Ok(())
    }

    #[test]
    fn linearizability_rejects_double_claim_and_stale_balance() -> Result<(), String> {
        // 1. Reject double ClaimDispatch winning concurrently.
        let mut double_claim = LinearizabilityTester::new(QuotaSpec::new(test_config()));
        double_claim.on_invret(
            1,
            QuotaOp::Admit {
                attempt_id: "a1".into(),
                account: AccountRole::Lender,
                bound: 2,
            },
            QuotaRet::Admit {
                ok: true,
                allowed: true,
                state: Some(AttemptLifecycle::Admitted),
                reason: Some("allowed".into()),
                error: None,
            },
        )?;
        double_claim.on_invoke(
            1,
            QuotaOp::ClaimDispatch {
                attempt_id: "a1".into(),
            },
        )?;
        double_claim.on_invoke(
            2,
            QuotaOp::ClaimDispatch {
                attempt_id: "a1".into(),
            },
        )?;
        double_claim.on_return(
            1,
            QuotaRet::ClaimDispatch {
                ok: true,
                fence: 1,
                error: None,
            },
        )?;
        double_claim.on_return(
            2,
            QuotaRet::ClaimDispatch {
                ok: true,
                fence: 1,
                error: None,
            },
        )?;
        assert!(!double_claim.is_consistent());

        // 2. Reject stale BudgetBalance read strictly after GrantLoan completed.
        let mut stale_read = LinearizabilityTester::new(QuotaSpec::new(test_config()));
        stale_read.on_invret(
            1,
            QuotaOp::GrantLoan {
                loan_id: "l1".into(),
                amount: 4,
            },
            QuotaRet::GrantLoan {
                ok: true,
                amount: 4,
                returned: 0,
                outstanding: 4,
                state: Some(LoanLifecycle::Open),
                error: None,
            },
        )?;
        stale_read.on_invret(
            2,
            QuotaOp::BudgetBalance {
                account: AccountRole::Lender,
            },
            QuotaRet::BudgetBalance {
                ok: true,
                limit: 10,
                held: 0,
                consumed: 0,
                credited: 0,
                debited: 0, // stale: must be 4!
                available: 10,
                error: None,
            },
        )?;
        assert!(!stale_read.is_consistent());
        Ok(())
    }

    #[test]
    fn verify_checked_in_linearizability_histories() {
        let mem_jsonl = include_str!("../traces/linearizability_memory.jsonl");
        let mem_report = verify_linearizability_jsonl(mem_jsonl)
            .expect("memoryStore linearizability history must be linearizable");
        assert!(mem_report.total_operations >= 10);

        let sqlite_jsonl = include_str!("../traces/linearizability_sqlite.jsonl");
        let sqlite_report = verify_linearizability_jsonl(sqlite_jsonl)
            .expect("sqlstore SQLite linearizability history must be linearizable");
        assert!(sqlite_report.total_operations >= 10);

        let postgres_jsonl = include_str!("../traces/linearizability_postgres.jsonl");
        let postgres_report = verify_linearizability_jsonl(postgres_jsonl)
            .expect("sqlstore PostgreSQL linearizability history must be linearizable");
        assert!(postgres_report.total_operations >= 10);
    }
}
