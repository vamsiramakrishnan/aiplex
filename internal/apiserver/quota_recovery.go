package apiserver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// The recovery loop finishes what calls left behind: accepted usage that could not
// be booked at once, attempts that nobody finished, expired loans and interrupted
// organization allocations. Every replica works for every tenant. The store decides
// which replica gets a record, so they need no leader.
const (
	quotaRecoveryPage = 100
	// quotaRecoveryTime bounds one operation of a tenant in a pass. The other
	// tenants would have to wait for a longer one.
	quotaRecoveryTime = 10 * time.Second
	// quotaIdlePages bounds how many pages without anything to do one operation
	// reads in a pass. It reads a longer list over several passes.
	quotaIdlePages = 10
	// quotaAuditTime is the share of a pass that the first audit gets.
	quotaAuditTime = time.Second
	// quotaBacklogWarnAfter is far more than booking the usage of a call takes,
	// even if the database is busy.
	quotaBacklogWarnAfter = time.Minute
	quotaBacklogRemind    = 5 * time.Minute
	quotaRemind           = time.Hour
)

type quotaRecoveryRunner interface {
	AuditAttempts(context.Context, string) (quotaplex.AttemptAudit, error)
	RunOnce(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
	RecoverAttempts(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
	ReconcileLoans(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
	ReconcileOrganizationAllocations(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
}

// quotaOperations each go through a list of a tenant page by page.
var quotaOperations = [...]struct {
	name string
	page func(quotaRecoveryRunner, context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
}{
	{"usage", quotaRecoveryRunner.RunOnce},
	{"attempts", quotaRecoveryRunner.RecoverAttempts},
	{"loans", quotaRecoveryRunner.ReconcileLoans},
	{"organization allocations", quotaRecoveryRunner.ReconcileOrganizationAllocations},
}

type quotaWorker struct {
	tenant   string
	recovery quotaRecoveryRunner

	// Only the recovery loop uses these. A scan adds up the pages of an operation
	// from the start of its list to NextAfterID.
	scans           [len(quotaOperations)]quotaplex.RecoveryReport
	failureReminder [len(quotaOperations)]quotaReminder
	unknownReminder quotaReminder
	backlogReminder quotaReminder
	auditing        bool // the first audit has begun and is not complete

	// What the last complete scans found, guarded by quotaRuntime.figuresMu. nil
	// means that there was none yet.
	unknown     *quotaplex.UnknownExposure
	completedAt time.Time // of unknown
	backlog     *quotaplex.EvidenceBacklog
	failed      [len(quotaOperations)]int
}

// quotaReminder keeps a standing problem from filling the log. The same finding is
// due again only after a while, another one at once. Figures do not belong in a
// finding: on a busy tenant they differ in every pass.
type quotaReminder struct {
	finding string
	at      time.Time
}

func (r *quotaReminder) due(finding string, now time.Time, every time.Duration) bool {
	if finding == r.finding && !now.Before(r.at) && now.Sub(r.at) < every {
		return false
	}
	r.finding, r.at = finding, now
	return true
}

func (m *quotaRuntime) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	var renewals sync.WaitGroup
	defer renewals.Wait()
	renewals.Go(func() { m.renewReplica(ctx) })
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		m.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// renewReplica keeps this process in the register of replicas. It has its own
// timer, because a pass can take longer than the others wait for a renewal.
func (m *quotaRuntime) renewReplica(ctx context.Context) {
	ticker := time.NewTicker(quotaplex.ReplicaRenewal)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		bounded, cancel := context.WithTimeout(ctx, quotaplex.ReplicaRenewal)
		removed, err := m.replica.Renew(bounded)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Warn().Str("replica", m.replica.ID()).Str("category", accounting.ClassifyQuotaUnavailableError(err)).Msg("quota replica could not show that it is running; if this goes on, the others take its open calls for lost")
		}
		if len(removed) > 0 {
			log.Warn().Strs("replicas", removed).Msg("quota replicas stopped without signing off; the calls they had open become unknown and keep their budget")
		}
	}
}

func (m *quotaRuntime) pass(ctx context.Context) {
	m.warnLimitExpiry()
	m.repeatReports(ctx)
	for i := range m.workers {
		w := &m.workers[i]
		m.audit(ctx, w)
		for operation := range quotaOperations {
			m.sweep(ctx, w, operation)
		}
	}
}

// repeatReports tells the store how calls ended that it did not take at the time.
// Unlike the rest of a pass, no other replica can do this.
func (m *quotaRuntime) repeatReports(ctx context.Context) {
	bounded, cancel := context.WithTimeout(ctx, quotaRecoveryTime)
	defer cancel()
	taken, err := m.host.Unreported().Retry(bounded)
	if taken > 0 {
		log.Info().Int("calls", taken).Msg("the quota store has now taken how these calls ended")
	}
	if err == nil {
		m.reportReminder = quotaReminder{}
		return
	}
	if ctx.Err() == nil && m.reportReminder.due("waiting", m.now(), quotaBacklogRemind) {
		log.Warn().Int("calls", m.host.Unreported().Len()).Str("category", accounting.ClassifyQuotaUnavailableError(err)).
			Msg("calls have ended, but the quota store does not take it; they hold their budget until it does")
	}
}

// lastReports is for the end of the process. What the store does not take now is
// lost: the other replicas only find out that the calls have no maker any more.
func (m *quotaRuntime) lastReports(ctx context.Context) {
	_, err := m.host.Unreported().Retry(ctx)
	m.warnLost(err)
}

func (m *quotaRuntime) warnLost(err error) {
	if calls := m.host.Unreported().Len(); calls > 0 {
		log.Error().Int("calls", calls).Str("category", accounting.ClassifyQuotaUnavailableError(err)).
			Msg("the quota store did not take how these calls ended; they become unknown, and what is known about their usage is lost")
	}
}

// audit looks for open attempts that are not on their list, such as those of an
// earlier release. Until it has been through all attempts once, the reports about
// open attempts are incomplete, so it does more than a page per pass until then.
func (m *quotaRuntime) audit(ctx context.Context, w *quotaWorker) {
	for start := time.Now(); ctx.Err() == nil; {
		bounded, cancel := context.WithTimeout(ctx, quotaRecoveryTime)
		audit, err := w.recovery.AuditAttempts(bounded, w.tenant)
		cancel()
		if err != nil {
			m.warnFailedPage(ctx, w, "attempt audit", err)
			return
		}
		if w.auditing == audit.Complete {
			w.auditing = !audit.Complete
			if w.auditing {
				log.Info().Str("tenant", w.tenant).Msg("quota attempt audit has started; figures about unknown attempts follow when all recorded attempts have been read once")
			} else {
				log.Info().Str("tenant", w.tenant).Msg("quota attempt audit is complete")
			}
		}
		if audit.Complete || !audit.Due || time.Since(start) > quotaAuditTime {
			return
		}
	}
}

// sweep goes on with the scan of one operation. It does not stop while the pages
// have something to do, so that a backlog goes down as fast as the store can write.
func (m *quotaRuntime) sweep(ctx context.Context, w *quotaWorker, operation int) {
	bounded, cancel := context.WithTimeout(ctx, quotaRecoveryTime)
	defer cancel()
	scan := &w.scans[operation]
	for idle := 0; idle < quotaIdlePages; {
		page, err := quotaOperations[operation].page(w.recovery, bounded, quotaplex.RecoveryPage{TenantID: w.tenant, AfterID: scan.NextAfterID, Limit: quotaRecoveryPage})
		if err == nil || page.Scanned > 0 {
			scan.Merge(page) // of a page that failed, the part up to NextAfterID counts
		}
		if err != nil {
			// A pass that only ran out of time goes on where it stopped.
			if page.Scanned == 0 || !errors.Is(err, context.DeadlineExceeded) {
				m.warnFailedPage(ctx, w, quotaOperations[operation].name, err)
			}
			return
		}
		if page.Done {
			m.publish(w, operation, *scan)
			*scan = quotaplex.RecoveryReport{}
			return
		}
		if !page.Progress() {
			idle++
		}
	}
}

// warnFailedPage reports a page that has to be read again. A pass gives up the
// operation then, so this is at most one line per operation, tenant and pass.
func (m *quotaRuntime) warnFailedPage(ctx context.Context, w *quotaWorker, operation string, err error) {
	if ctx.Err() != nil {
		return // the process is stopping
	}
	line := log.Error().Str("tenant", w.tenant).Str("operation", operation).Str("category", accounting.ClassifyQuotaUnavailableError(err))
	if operation != "attempts" {
		line.Msg("quota recovery pass failed")
		return
	}
	m.figuresMu.Lock()
	at := w.completedAt
	m.figuresMu.Unlock()
	age := "never"
	if !at.IsZero() {
		age = quotaAge(m.now().Sub(at), true)
	}
	line.Str("last_complete_scan", age).Msg("quota unknown-attempt scan page failed; the published figures are from the last complete scan")
}

// publish shows what a complete scan found. Nobody sees a part of a scan, because
// it could understate what is open.
func (m *quotaRuntime) publish(w *quotaWorker, operation int, scan quotaplex.RecoveryReport) {
	if scan.Unknown != nil && scan.Unknown.Unaudited {
		scan.Unknown = nil
	}
	failures, codes := scan.Failed, map[string]int{}
	for _, failure := range scan.Failures {
		codes[failure.Code]++
	}
	if scan.Backlog != nil {
		failures, codes = 0, scan.Backlog.Failing
		for _, events := range codes {
			failures += events
		}
	}
	m.figuresMu.Lock()
	w.failed[operation] = failures
	if scan.Unknown != nil {
		w.unknown, w.completedAt = scan.Unknown, m.now()
	}
	if scan.Backlog != nil {
		w.backlog = scan.Backlog
	}
	m.figuresMu.Unlock()
	m.warnFailures(w, operation, failures, codes)
	m.warnBacklog(w, scan.Backlog)
	m.warnUnknown(w, scan.Unknown)
	if scan.Abandoned > 0 {
		log.Warn().Str("tenant", w.tenant).Int("attempts", scan.Abandoned).
			Msg("nobody can report the outcome of these quota attempts any more; they are unknown now and keep their budget")
	}
}

// warnFailures reports work that failed and is tried again. The codes come from a
// fixed set. Event IDs and provider evidence never go into the log.
func (m *quotaRuntime) warnFailures(w *quotaWorker, operation, failures int, codes map[string]int) {
	reminder := &w.failureReminder[operation]
	if failures == 0 {
		*reminder = quotaReminder{}
		return
	}
	if !reminder.due(strings.Join(slices.Sorted(maps.Keys(codes)), " "), m.now(), quotaRemind) {
		return
	}
	warn := log.Warn().Str("tenant", w.tenant).Str("operation", quotaOperations[operation].name).Int("failed", failures).Interface("codes", codes)
	if codes["model_version_mismatch"]+codes["model_version_missing"] > 0 {
		warn.Str("action", "Run aiplex quota inventory terminal-pending for the event IDs and aiplex quota evidence for the model version of each. Compare it with the provider's evidence, keep the holds until the review is done and do not replay provider calls.")
	}
	warn.Msg("quota recovery has pending failures")
}

// quotaBacklogLate reports whether calls that have ended wait longer for their
// booking than the loop needs for it.
func quotaBacklogLate(backlog *quotaplex.EvidenceBacklog) bool {
	age, known := backlog.OldestAge()
	return backlog.Events > 0 && (!known || age > quotaBacklogWarnAfter)
}

func (m *quotaRuntime) warnBacklog(w *quotaWorker, backlog *quotaplex.EvidenceBacklog) {
	if backlog == nil {
		return
	}
	if !quotaBacklogLate(backlog) {
		w.backlogReminder = quotaReminder{}
		return
	}
	if !w.backlogReminder.due("late", m.now(), quotaBacklogRemind) {
		return
	}
	log.Warn().Str("tenant", w.tenant).Int("events", backlog.Events).Str("oldest_age", quotaAge(backlog.OldestAge())).
		Msg("the usage of finished calls waits to be booked; the calls still hold their budget and permits")
}

// quotaUnknownAging reports whether attempts have been unknown for longer than
// unknown_warn_after, or for how long is not known.
func (m *quotaRuntime) quotaUnknownAging(scan *quotaplex.UnknownExposure) bool {
	age, known := scan.OldestAge()
	return scan.Attempts > 0 && (!known || age > m.warnAfter)
}

func (m *quotaRuntime) warnUnknown(w *quotaWorker, scan *quotaplex.UnknownExposure) {
	if scan == nil {
		return
	}
	aging := m.quotaUnknownAging(scan)
	if !aging && scan.Unreadable == 0 {
		w.unknownReminder = quotaReminder{}
		return
	}
	if !w.unknownReminder.due(fmt.Sprintf("aging=%t unreadable=%t", aging, scan.Unreadable > 0), m.now(), quotaRemind) {
		return
	}
	if !aging {
		log.Warn().Str("tenant", w.tenant).Int("unreadable", scan.Unreadable).Int("attempts", scan.Attempts).Msg("quota attempt records could not be read; unknown attempts and their exposure may be understated")
		return
	}
	exposure := make([]string, 0, len(scan.Exposure))
	for _, e := range scan.Exposure {
		exposure = append(exposure, e.String())
	}
	log.Warn().Str("tenant", w.tenant).Int("attempts", scan.Attempts).Str("oldest_age", quotaAge(scan.OldestAge())).Str("threshold", m.warnAfter.String()).Int("undated", scan.UndatedAttempts).Int("unreadable", scan.Unreadable).Bool("exposure_complete", scan.Complete()).Strs("exposure", exposure).Msg("quota attempts in the unknown state are older than the warning threshold and still hold budget")
}

// quotaAge shows an age that may be unknown.
func quotaAge(age time.Duration, known bool) string {
	if !known {
		return "unknown"
	}
	return age.Round(time.Second).String()
}

// unknownMetrics sums the last complete scan of every tenant. It reports
// nothing until every tenant has completed one, so a missing tenant is never
// shown as zero.
func (m *quotaRuntime) unknownMetrics() (telemetry.QuotaUnknown, bool) {
	m.figuresMu.Lock()
	defer m.figuresMu.Unlock()
	if len(m.workers) == 0 {
		return telemetry.QuotaUnknown{}, false
	}
	var total quotaplex.UnknownExposure
	for i := range m.workers {
		if m.workers[i].unknown == nil {
			return telemetry.QuotaUnknown{}, false
		}
		total.Merge(*m.workers[i].unknown)
	}
	out := telemetry.QuotaUnknown{Attempts: int64(total.Attempts), Undated: int64(total.UndatedAttempts), Unreadable: int64(total.Unreadable)}
	// Each tenant's age is taken at its own scan; the oldest is the largest.
	for i := range m.workers {
		if age, ok := m.workers[i].unknown.OldestAge(); ok && age > out.OldestAge {
			out.OldestAge = age
		}
	}
	out.OldestAgeKnown = total.Attempts > 0 && total.UndatedAttempts == 0
	// The stalest tenant decides how old the figures are.
	now := m.now()
	for i := range m.workers {
		if age := now.Sub(m.workers[i].completedAt); age > out.ScanAge {
			out.ScanAge = age
		}
	}
	for _, e := range total.Exposure {
		known := int64(e.Attempts - e.UncomputedAttempts)
		if known == 0 && e.KnownPart > 0 {
			// A flagged cost can carry a known lower bound (see attemptExposure).
			known = 1
		}
		out.Exposure = append(out.Exposure, telemetry.QuotaExposure{Meter: e.MeterID, Unit: e.Unit, Currency: e.Currency, Scale: int(e.Scale), KnownPart: e.KnownPart, KnownAttempts: known, Complete: e.Quantity != nil, Uncomputed: int64(e.UncomputedAttempts)})
	}
	return out, true
}

// recoveryFigures returns what the last complete scans of a tenant found. unknown
// and backlog are nil before the first one.
func (m *quotaRuntime) recoveryFigures(tenant string) (unknown *quotaplex.UnknownExposure, backlog *quotaplex.EvidenceBacklog, failures int) {
	m.figuresMu.Lock()
	defer m.figuresMu.Unlock()
	for i := range m.workers {
		if w := &m.workers[i]; w.tenant == tenant {
			for _, failed := range w.failed {
				failures += failed
			}
			return w.unknown, w.backlog, failures
		}
	}
	return nil, nil, 0
}

// recoveryHealth adds up what every tenant's last complete scans found. The backlog
// is unknown until every tenant has completed one.
func (m *quotaRuntime) recoveryHealth() (failures int64, backlog *telemetry.QuotaBacklog) {
	m.figuresMu.Lock()
	defer m.figuresMu.Unlock()
	total, scanned := telemetry.QuotaBacklog{OldestAgeKnown: true}, len(m.workers) > 0
	for i := range m.workers {
		w := &m.workers[i]
		for _, failed := range w.failed {
			failures += int64(failed)
		}
		if w.backlog == nil {
			scanned = false
			continue
		}
		if w.backlog.Events == 0 {
			continue
		}
		age, known := w.backlog.OldestAge()
		total.Events += int64(w.backlog.Events)
		total.OldestAge = max(total.OldestAge, age)
		total.OldestAgeKnown = total.OldestAgeKnown && known
	}
	if !scanned {
		return failures, nil
	}
	return failures, &total
}
