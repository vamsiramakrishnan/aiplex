package quotaplex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const memoryShardCount = 64

type recordKey struct{ kind, id string }

type memEntry struct {
	version uint64
	val     any
	raw     json.RawMessage
	size    int
}

type memRecordShard struct {
	mu      sync.RWMutex
	records map[recordKey]memEntry
}

type memoryTenant struct {
	shards             [memoryShardCount]memRecordShard
	nextVersion        atomic.Uint64
	scanGen            atomic.Uint64
	writeGate          chan struct{}
	pessimisticWaiters atomic.Int32
}

type memoryTenantShard struct {
	mu      sync.Mutex
	tenants map[string]*memoryTenant
}

// MemoryStore is an executable transaction reference, not durable storage.
// Independent engines sharing this instance share one atomic tenant boundary.
type MemoryStore struct {
	shards [memoryShardCount]memoryTenantShard
}

// NewMemoryStore constructs an in-memory transactional quota store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{}
}

func fnv32aKey(kind, id string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(kind); i++ {
		h ^= uint32(kind[i])
		h *= 16777619
	}
	h ^= 0xff
	h *= 16777619
	for i := 0; i < len(id); i++ {
		h ^= uint32(id[i])
		h *= 16777619
	}
	return h
}

func shardIndex(k recordKey) int {
	return int(fnv32aKey(k.kind, k.id) & (memoryShardCount - 1))
}

func (s *MemoryStore) tenantFor(tenant string) *memoryTenant {
	var h uint32 = 2166136261
	for i := 0; i < len(tenant); i++ {
		h ^= uint32(tenant[i])
		h *= 16777619
	}
	shard := &s.shards[h&(memoryShardCount-1)]
	shard.mu.Lock()
	if shard.tenants == nil {
		shard.tenants = make(map[string]*memoryTenant)
	}
	t := shard.tenants[tenant]
	if t == nil {
		gate := make(chan struct{}, 1)
		gate <- struct{}{}
		t = &memoryTenant{writeGate: gate}
		t.nextVersion.Store(1)
		for i := range t.shards {
			t.shards[i].records = make(map[recordKey]memEntry)
		}
		shard.tenants[tenant] = t
	}
	shard.mu.Unlock()
	return t
}

func validateTxArgs(ctx context.Context, tenant string, fn func(Tx) error) error {
	if ctx == nil || fn == nil {
		return fmt.Errorf("quota transaction needs context and callback")
	}
	if err := ValidateStoreCoordinate(tenant, "transaction", "transaction"); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *MemoryStore) Update(ctx context.Context, tenant string, fn func(Tx) error) error {
	if err := validateTxArgs(ctx, tenant, fn); err != nil {
		return err
	}
	t := s.tenantFor(tenant)
	if t.pessimisticWaiters.Load() == 0 {
		handled, err := runOptimisticUpdate(ctx, tenant, t, fn)
		if handled {
			return err
		}
	}
	return runPessimisticUpdate(ctx, tenant, t, fn)
}

func (s *MemoryStore) View(ctx context.Context, tenant string, fn func(Tx) error) error {
	if err := validateTxArgs(ctx, tenant, fn); err != nil {
		return err
	}
	t := s.tenantFor(tenant)
	for attempt := 0; attempt < 3; attempt++ {
		handled, err := runOptimisticView(ctx, tenant, t, fn)
		if handled {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return runLockedView(ctx, tenant, t, fn)
}

func runOptimisticView(ctx context.Context, tenant string, t *memoryTenant, fn func(Tx) error) (bool, error) {
	tx := newMemoryTx(ctx, tenant, t, true, false)
	err := fn(tx)
	tx.active = false
	if err == nil && tx.err != nil {
		err = tx.err
	}
	if err == nil {
		err = ctx.Err()
	}
	if !t.consistent(tx) {
		return false, nil
	}
	return true, err
}

func runLockedView(ctx context.Context, tenant string, t *memoryTenant, fn func(Tx) error) error {
	for i := range t.shards {
		t.shards[i].mu.RLock()
	}
	defer func() {
		for i := range t.shards {
			t.shards[i].mu.RUnlock()
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	tx := newMemoryTx(ctx, tenant, t, true, true)
	err := fn(tx)
	tx.active = false
	if err == nil && tx.err != nil {
		err = tx.err
	}
	if err == nil {
		err = ctx.Err()
	}
	return err
}

func runOptimisticUpdate(ctx context.Context, tenant string, t *memoryTenant, fn func(Tx) error) (bool, error) {
	tx := newMemoryTx(ctx, tenant, t, false, false)
	err := fn(tx)
	tx.active = false
	if err == nil && tx.err != nil {
		err = tx.err
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		if !t.consistent(tx) {
			return false, nil
		}
		return true, err
	}
	if len(tx.staged) == 0 {
		if !t.consistent(tx) {
			return false, nil
		}
		return true, nil
	}
	if !tx.tryCommit() {
		return false, nil
	}
	return true, nil
}

func runPessimisticUpdate(ctx context.Context, tenant string, t *memoryTenant, fn func(Tx) error) error {
	t.pessimisticWaiters.Add(1)
	defer t.pessimisticWaiters.Add(-1)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.writeGate:
	}
	defer func() { t.writeGate <- struct{}{} }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		tx := newMemoryTx(ctx, tenant, t, false, false)
		err := fn(tx)
		tx.active = false
		if err == nil && tx.err != nil {
			err = tx.err
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			if !t.consistent(tx) {
				runtime.Gosched()
				continue
			}
			return err
		}
		if len(tx.staged) == 0 {
			if t.consistent(tx) {
				return nil
			}
			runtime.Gosched()
			continue
		}
		if !tx.tryCommit() {
			runtime.Gosched()
			continue
		}
		return nil
	}
}

func (t *memoryTenant) consistent(tx *memoryTx) bool {
	if !tx.hasRead && !tx.usedScan {
		return true
	}
	mask := tx.shardMask
	if tx.usedScan {
		mask = ^uint64(0)
	}
	for m := mask; m != 0; m &= m - 1 {
		t.shards[bits.TrailingZeros64(m)].mu.RLock()
	}
	ok := tx.validLocked()
	for m := mask; m != 0; m &= m - 1 {
		t.shards[bits.TrailingZeros64(m)].mu.RUnlock()
	}
	return ok
}

type txSlot struct {
	entry   memEntry
	version uint64
	loaded  bool
	touched bool
}

type memoryTx struct {
	ctx          context.Context
	tenant       string
	storeTenant  *memoryTenant
	slots        map[recordKey]txSlot
	staged       map[recordKey]memEntry
	shardMask    uint64
	touchedCount int
	bytes        int
	readBytes    int
	readOnly     bool
	active       bool
	holdRLock    bool
	hasRead      bool
	usedScan     bool
	hasScanGen   bool
	startScanGen uint64
	err          error
}

func newMemoryTx(ctx context.Context, tenant string, t *memoryTenant, readOnly, holdRLock bool) *memoryTx {
	return &memoryTx{
		ctx:         ctx,
		tenant:      tenant,
		storeTenant: t,
		slots:       make(map[recordKey]txSlot, 8),
		readOnly:    readOnly,
		active:      true,
		holdRLock:   holdRLock,
	}
}

func (t *memoryTx) validLocked() bool {
	st := t.storeTenant
	if t.usedScan && (!t.hasScanGen || st.scanGen.Load() != t.startScanGen) {
		return false
	}
	for k, slot := range t.slots {
		if !slot.loaded {
			continue
		}
		shard := &st.shards[shardIndex(k)]
		cur, exists := shard.records[k]
		if !exists {
			if slot.version != 0 {
				return false
			}
		} else if cur.version != slot.version {
			return false
		}
	}
	return true
}

func (t *memoryTx) tryCommit() bool {
	st := t.storeTenant
	mask := t.shardMask
	if t.usedScan {
		mask = ^uint64(0)
	}
	for m := mask; m != 0; m &= m - 1 {
		st.shards[bits.TrailingZeros64(m)].mu.Lock()
	}
	defer func() {
		for m := mask; m != 0; m &= m - 1 {
			st.shards[bits.TrailingZeros64(m)].mu.Unlock()
		}
	}()
	if !t.validLocked() {
		return false
	}
	scanChanged := false
	for k, entry := range t.staged {
		shard := &st.shards[shardIndex(k)]
		_, existed := shard.records[k]
		if entry.val == nil && entry.raw == nil {
			if existed {
				delete(shard.records, k)
				scanChanged = true
			}
			continue
		}
		entry.version = st.nextVersion.Add(1)
		shard.records[k] = entry
		if !existed {
			scanChanged = true
		}
	}
	if scanChanged {
		st.scanGen.Add(1)
	}
	return true
}

func (t *memoryTx) fail(err error) error {
	if err != nil && !errors.Is(err, ErrNotFound) && t.err == nil {
		t.err = err
	}
	return err
}

func (t *memoryTx) ensureLoaded(k recordKey) txSlot {
	if slot, ok := t.slots[k]; ok && slot.loaded {
		return slot
	}
	idx := shardIndex(k)
	shard := &t.storeTenant.shards[idx]
	if !t.holdRLock {
		shard.mu.RLock()
	}
	entry, exists := shard.records[k]
	scanGen := t.storeTenant.scanGen.Load()
	if !t.holdRLock {
		shard.mu.RUnlock()
	}
	t.shardMask |= 1 << idx
	t.hasRead = true
	if !t.hasScanGen {
		t.hasScanGen = true
		t.startScanGen = scanGen
	}
	slot := txSlot{loaded: true}
	if exists {
		slot.entry = entry
		slot.version = entry.version
	}
	t.slots[k] = slot
	return slot
}

func (t *memoryTx) touch(kind, id string, write bool) (recordKey, error) {
	k := recordKey{kind, id}
	if !t.active {
		return k, ErrTransactionClosed
	}
	if t.err != nil {
		return k, t.err
	}
	if err := t.ctx.Err(); err != nil {
		return k, t.fail(err)
	}
	if err := ValidateStoreCoordinate(t.tenant, kind, id); err != nil {
		return k, t.fail(err)
	}
	if write && t.readOnly {
		return k, t.fail(ErrReadOnly)
	}
	slot := t.slots[k]
	if !slot.touched {
		if t.touchedCount >= MaxTransactionRecords {
			return k, t.fail(ErrTransactionLimit)
		}
		if !slot.loaded {
			slot = t.ensureLoaded(k)
		}
		slot.touched = true
		t.slots[k] = slot
		t.touchedCount++
		t.readBytes += slot.entry.size
		if t.readBytes+t.bytes > MaxTransactionBytes {
			return k, t.fail(ErrTransactionLimit)
		}
	}
	return k, nil
}

func (t *memoryTx) entry(k recordKey) (memEntry, bool) {
	if t.staged != nil {
		if e, ok := t.staged[k]; ok {
			return e, e.val != nil || e.raw != nil
		}
	}
	if slot, ok := t.slots[k]; ok && slot.loaded {
		return slot.entry, slot.entry.val != nil || slot.entry.raw != nil
	}
	return memEntry{}, false
}

func (t *memoryTx) Prefetch(keys []Key) error {
	if !t.active {
		return ErrTransactionClosed
	}
	if t.err != nil {
		return t.err
	}
	if err := t.ctx.Err(); err != nil {
		return t.fail(err)
	}
	if len(keys) > MaxTransactionRecords {
		return t.fail(ErrTransactionLimit)
	}
	t.preloadKeys(keys)
	for _, key := range keys {
		if _, err := t.touch(key.Kind, key.ID, false); err != nil {
			return err
		}
	}
	return nil
}

func (t *memoryTx) preloadKeys(keys []Key) {
	if len(keys) == 0 {
		return
	}
	var mask uint64
	for _, key := range keys {
		if err := ValidateStoreCoordinate(t.tenant, key.Kind, key.ID); err != nil {
			continue
		}
		k := recordKey{key.Kind, key.ID}
		if slot, ok := t.slots[k]; ok && slot.loaded {
			continue
		}
		mask |= 1 << shardIndex(k)
	}
	if mask == 0 {
		return
	}
	if !t.holdRLock {
		for m := mask; m != 0; m &= m - 1 {
			t.storeTenant.shards[bits.TrailingZeros64(m)].mu.RLock()
		}
		defer func() {
			for m := mask; m != 0; m &= m - 1 {
				t.storeTenant.shards[bits.TrailingZeros64(m)].mu.RUnlock()
			}
		}()
	}
	t.shardMask |= mask
	t.hasRead = true
	if !t.hasScanGen {
		t.hasScanGen = true
		t.startScanGen = t.storeTenant.scanGen.Load()
	}
	for _, key := range keys {
		if err := ValidateStoreCoordinate(t.tenant, key.Kind, key.ID); err != nil {
			continue
		}
		k := recordKey{key.Kind, key.ID}
		if slot, ok := t.slots[k]; ok && slot.loaded {
			continue
		}
		entry, exists := t.storeTenant.shards[shardIndex(k)].records[k]
		if exists {
			t.slots[k] = txSlot{entry: entry, version: entry.version, loaded: true}
		} else {
			t.slots[k] = txSlot{loaded: true}
		}
	}
}

func (t *memoryTx) Get(kind, id string, out any) error {
	k, err := t.touch(kind, id, false)
	if err != nil {
		return err
	}
	entry, ok := t.entry(k)
	if !ok {
		return ErrNotFound
	}
	return t.fail(decodeInto(entry, out))
}

func (t *memoryTx) write(kind, id string, value any, create bool) error {
	k, err := t.touch(kind, id, true)
	if err != nil {
		return err
	}
	if _, exists := t.entry(k); create && exists {
		return t.fail(ErrConflict)
	}
	entry, err := encodeEntry(value)
	if err != nil {
		return t.fail(err)
	}
	if t.staged == nil {
		t.staged = make(map[recordKey]memEntry, 4)
	}
	previous := t.staged[k].size
	if t.readBytes+t.bytes-previous+entry.size > MaxTransactionBytes {
		return t.fail(ErrTransactionLimit)
	}
	t.bytes = t.bytes - previous + entry.size
	t.staged[k] = entry
	return nil
}

func (t *memoryTx) Put(kind, id string, value any) error    { return t.write(kind, id, value, false) }
func (t *memoryTx) Create(kind, id string, value any) error { return t.write(kind, id, value, true) }

func (t *memoryTx) Delete(kind, id string) error {
	k, err := t.touch(kind, id, true)
	if err != nil {
		return err
	}
	if _, ok := t.entry(k); !ok {
		return ErrNotFound
	}
	if t.staged == nil {
		t.staged = make(map[recordKey]memEntry, 2)
	}
	t.bytes -= t.staged[k].size
	t.staged[k] = memEntry{}
	return nil
}

func (t *memoryTx) List(kind string) ([]Record, error) {
	return t.scan(kind, "", MaxTransactionRecords+1)
}

func (t *memoryTx) Scan(kind, afterID string, limit int) ([]Record, error) {
	if limit < 1 || limit > MaxTransactionRecords {
		return nil, t.fail(ErrTransactionLimit)
	}
	return t.scan(kind, afterID, limit)
}

func (t *memoryTx) scan(kind, afterID string, limit int) ([]Record, error) {
	if err := t.validateScanArgs(kind, afterID); err != nil {
		return nil, err
	}
	ordered := t.collectScanKeys(kind, afterID)
	out := make([]Record, 0, min(len(ordered), limit))
	for _, id := range ordered {
		k, err := t.touch(kind, id, false)
		if err != nil {
			return nil, err
		}
		if entry, ok := t.entry(k); ok {
			raw, err := entryToRaw(entry)
			if err != nil {
				return nil, t.fail(err)
			}
			out = append(out, Record{Kind: kind, ID: id, Value: raw})
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func (t *memoryTx) validateScanArgs(kind, afterID string) error {
	if !t.active {
		return ErrTransactionClosed
	}
	if t.err != nil {
		return t.err
	}
	if err := t.ctx.Err(); err != nil {
		return t.fail(err)
	}
	if err := ValidateStoreCoordinate(t.tenant, kind, "list"); err != nil {
		return t.fail(err)
	}
	if afterID != "" {
		if err := ValidateStoreCoordinate(t.tenant, kind, afterID); err != nil {
			return t.fail(err)
		}
	}
	return nil
}

func (t *memoryTx) collectScanKeys(kind, afterID string) []string {
	ids := make(map[string]bool)
	if !t.holdRLock {
		for i := range t.storeTenant.shards {
			t.storeTenant.shards[i].mu.RLock()
		}
	}
	scanGen := t.storeTenant.scanGen.Load()
	for i := range t.storeTenant.shards {
		for k, entry := range t.storeTenant.shards[i].records {
			if k.kind == kind && k.id > afterID {
				ids[k.id] = true
				if prev, ok := t.slots[k]; !ok || !prev.loaded {
					t.slots[k] = txSlot{entry: entry, version: entry.version, loaded: true}
				}
			}
		}
	}
	if !t.holdRLock {
		for i := range t.storeTenant.shards {
			t.storeTenant.shards[i].mu.RUnlock()
		}
	}
	t.shardMask = ^uint64(0)
	t.hasRead = true
	if !t.hasScanGen {
		t.hasScanGen = true
		t.startScanGen = scanGen
	}
	t.usedScan = true
	for k := range t.staged {
		if k.kind == kind && k.id > afterID {
			ids[k.id] = true
		}
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	return ordered
}

const fastEntryMaxSize = MaxRecordBytes / 8

func encodeEntry(value any) (memEntry, error) {
	if cloned, size, ok := fastCloneAndSize(value); ok && size <= fastEntryMaxSize {
		return memEntry{val: cloned, size: size}, nil
	}
	raw, err := EncodeStoreValue(value)
	if err != nil {
		return memEntry{}, err
	}
	return memEntry{raw: raw, size: len(raw)}, nil
}

func fastCloneAndSize(value any) (any, int, bool) {
	if cloned, size, ok := fastCloneHotRecord(value); ok {
		return cloned, size, true
	}
	return fastClonePolicyOrScalar(value)
}

func fastCloneHotRecord(value any) (any, int, bool) {
	switch v := value.(type) {
	case attemptRecord:
		return cloneAttemptRecord(v), estimateAttemptSize(v), true
	case *attemptRecord:
		if v == nil {
			return nil, 0, false
		}
		return cloneAttemptRecord(*v), estimateAttemptSize(*v), true
	case budgetRecord:
		return cloneBudgetRecord(v), estimateBudgetSize(v), true
	case *budgetRecord:
		if v == nil {
			return nil, 0, false
		}
		return cloneBudgetRecord(*v), estimateBudgetSize(*v), true
	case rateRecord:
		v.At = cloneTime(v.At)
		return v, 48 + len(v.Shape) + len(v.Available), true
	case *rateRecord:
		if v == nil {
			return nil, 0, false
		}
		cp := *v
		cp.At = cloneTime(cp.At)
		return cp, 48 + len(cp.Shape) + len(cp.Available), true
	case concurrencyRecord:
		return v, 32 + len(v.Shape), true
	case *concurrencyRecord:
		if v == nil {
			return nil, 0, false
		}
		return *v, 32 + len(v.Shape), true
	case ledgerEntry:
		return cloneLedgerEntry(v), 128 + len(v.Budgets)*64 + len(v.Usage)*32, true
	case *ledgerEntry:
		if v == nil {
			return nil, 0, false
		}
		return cloneLedgerEntry(*v), 128 + len(v.Budgets)*64 + len(v.Usage)*32, true
	default:
		return nil, 0, false
	}
}

func fastClonePolicyOrScalar(value any) (any, int, bool) {
	switch v := value.(type) {
	case usageRecord:
		return v, 32 + len(v.AttemptID) + len(v.Digest), true
	case *usageRecord:
		if v == nil {
			return nil, 0, false
		}
		return *v, 32 + len(v.AttemptID) + len(v.Digest), true
	case PolicyRef:
		return v, 48 + len(v.ID) + len(v.Digest), true
	case *PolicyRef:
		if v == nil {
			return nil, 0, false
		}
		return *v, 48 + len(v.ID) + len(v.Digest), true
	case policyRecord:
		return policyRecord{Reference: v.Reference, Policy: clonePolicy(v.Policy)}, 512 + len(v.Policy.Budgets)*256, true
	case *policyRecord:
		if v == nil {
			return nil, 0, false
		}
		return policyRecord{Reference: v.Reference, Policy: clonePolicy(v.Policy)}, 512 + len(v.Policy.Budgets)*256, true
	case lineageRecord:
		return v, 16 + len(v.Shape), true
	case PriceBook:
		return clonePriceBook(v), 64 + len(v.Prices)*64, true
	case string:
		return v, 2 + len(v), true
	case int:
		return v, 20, true
	case int64:
		return v, 20, true
	default:
		return nil, 0, false
	}
}

func decodeInto(entry memEntry, out any) error {
	if out == nil {
		return fmt.Errorf("quota record destination must be a nonnil pointer")
	}
	if entry.raw != nil {
		return DecodeStoreValue(entry.raw, out)
	}
	if ok, err := fastDecodeTyped(entry.val, out); ok {
		return err
	}
	raw, err := EncodeStoreValue(entry.val)
	if err != nil {
		return err
	}
	return DecodeStoreValue(raw, out)
}

func fastDecodeTyped(val, out any) (bool, error) {
	if ok, err := fastDecodeHotRecord(val, out); ok {
		return true, err
	}
	return fastDecodePolicyOrScalar(val, out)
}

func fastDecodeHotRecord(val, out any) (bool, error) {
	switch dst := out.(type) {
	case *attemptRecord:
		v, ok := val.(attemptRecord)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, cloneAttemptRecord(v))
	case *budgetRecord:
		v, ok := val.(budgetRecord)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, cloneBudgetRecord(v))
	case *rateRecord:
		v, ok := val.(rateRecord)
		if !ok {
			return false, nil
		}
		v.At = cloneTime(v.At)
		return true, assignTyped(dst, v)
	case *concurrencyRecord:
		v, ok := val.(concurrencyRecord)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, v)
	case *ledgerEntry:
		v, ok := val.(ledgerEntry)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, cloneLedgerEntry(v))
	default:
		return false, nil
	}
}

func fastDecodePolicyOrScalar(val, out any) (bool, error) {
	switch dst := out.(type) {
	case *usageRecord:
		v, ok := val.(usageRecord)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, v)
	case *PolicyRef:
		v, ok := val.(PolicyRef)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, v)
	case *policyRecord:
		v, ok := val.(policyRecord)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, policyRecord{Reference: v.Reference, Policy: clonePolicy(v.Policy)})
	case *lineageRecord:
		v, ok := val.(lineageRecord)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, v)
	case *PriceBook:
		v, ok := val.(PriceBook)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, clonePriceBook(v))
	case *string:
		v, ok := val.(string)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, v)
	case *int:
		v, ok := val.(int)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, v)
	case *int64:
		v, ok := val.(int64)
		if !ok {
			return false, nil
		}
		return true, assignTyped(dst, v)
	default:
		return false, nil
	}
}

func assignTyped[T any](dst *T, val T) error {
	if dst == nil {
		return fmt.Errorf("quota record destination must be a nonnil pointer")
	}
	*dst = val
	return nil
}

func entryToRaw(entry memEntry) (json.RawMessage, error) {
	if entry.raw != nil {
		return append(json.RawMessage(nil), entry.raw...), nil
	}
	return EncodeStoreValue(entry.val)
}

func estimateAttemptSize(a attemptRecord) int {
	return 512 + len(a.Plan.Budgets)*160 + len(a.Demand.Budgets)*160 + len(a.Demand.Principal.Membership.Groups)*48 + (len(a.Actual)+len(a.GrossActual)+len(a.ObservedUsage)+len(a.EstimatedUsage)+len(a.UsageBasis))*32 + len(a.ConcurrencyReferences)*48
}

func estimateBudgetSize(b budgetRecord) int {
	return 256 + len(b.Crossed)*48 + len(b.Rolling)*48
}

func cloneTime(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.Round(0)
}

func clonePeriod(p Period) Period {
	p.Start = cloneTime(p.Start)
	p.End = cloneTime(p.End)
	p.Anchor = cloneTime(p.Anchor)
	return p
}

func cloneWindow(w Window) Window {
	w.Start = cloneTime(w.Start)
	w.End = cloneTime(w.End)
	return w
}

func cloneSubject(s Subject) Subject {
	s.Membership.Groups = slices.Clone(s.Membership.Groups)
	s.Membership.IssuedAt = cloneTime(s.Membership.IssuedAt)
	s.Membership.ExpiresAt = cloneTime(s.Membership.ExpiresAt)
	return s
}

func cloneDemand(d Demand) Demand {
	if d.Context.MembershipSnapshotRef != nil {
		ref := *d.Context.MembershipSnapshotRef
		d.Context.MembershipSnapshotRef = &ref
	}
	d.Principal = cloneSubject(d.Principal)
	if d.Actor != nil {
		actor := cloneSubject(*d.Actor)
		d.Actor = &actor
	}
	d.ParentAttemptIDs = slices.Clone(d.ParentAttemptIDs)
	d.Bounds = maps.Clone(d.Bounds)
	d.TokenBoundGroups = maps.Clone(d.TokenBoundGroups)
	if d.Budgets != nil {
		budgets := make([]BudgetDraw, len(d.Budgets))
		for i, b := range d.Budgets {
			b.Period = clonePeriod(b.Period)
			b.Thresholds = slices.Clone(b.Thresholds)
			budgets[i] = b
		}
		d.Budgets = budgets
	}
	return d
}

func cloneDiscount(d ContractDiscount) ContractDiscount {
	if d.EffectiveUntil != nil {
		end := cloneTime(*d.EffectiveUntil)
		d.EffectiveUntil = &end
	}
	return d
}

func clonePlan(p Plan) Plan {
	if p.Discount != nil {
		d := cloneDiscount(*p.Discount)
		p.Discount = &d
	}
	p.Bounds = maps.Clone(p.Bounds)
	p.Meters = maps.Clone(p.Meters)
	p.Prices = slices.Clone(p.Prices)
	if p.Budgets != nil {
		budgets := make([]BudgetLimit, len(p.Budgets))
		for i, b := range p.Budgets {
			b.Window = cloneWindow(b.Window)
			if b.Period != nil {
				cp := clonePeriod(*b.Period)
				b.Period = &cp
			}
			b.MeterIDs = slices.Clone(b.MeterIDs)
			b.Thresholds = slices.Clone(b.Thresholds)
			budgets[i] = b
		}
		p.Budgets = budgets
	}
	p.Rates = slices.Clone(p.Rates)
	p.Concurrency = slices.Clone(p.Concurrency)
	return p
}

func cloneAttemptRecord(a attemptRecord) attemptRecord {
	a.Demand = cloneDemand(a.Demand)
	a.Plan = clonePlan(a.Plan)
	a.AdmittedAt = cloneTime(a.AdmittedAt)
	a.DispatchAt = cloneTime(a.DispatchAt)
	a.ReportUntil = cloneTime(a.ReportUntil)
	a.UnknownAt = cloneTime(a.UnknownAt)
	a.ObservedUsage = maps.Clone(a.ObservedUsage)
	a.EstimatedUsage = maps.Clone(a.EstimatedUsage)
	a.UsageBasis = maps.Clone(a.UsageBasis)
	a.Actual = maps.Clone(a.Actual)
	a.GrossActual = maps.Clone(a.GrossActual)
	a.ConcurrencyReferences = maps.Clone(a.ConcurrencyReferences)
	return a
}

func cloneBudgetRecord(b budgetRecord) budgetRecord {
	b.Window = cloneWindow(b.Window)
	b.RollingDebtUntil = cloneTime(b.RollingDebtUntil)
	if b.Crossed != nil {
		crossed := make([]ThresholdCross, len(b.Crossed))
		for i, c := range b.Crossed {
			c.At = cloneTime(c.At)
			crossed[i] = c
		}
		b.Crossed = crossed
	}
	if b.Rolling != nil {
		rolling := make([]rollingBucket, len(b.Rolling))
		for i, r := range b.Rolling {
			r.Start = cloneTime(r.Start)
			rolling[i] = r
		}
		b.Rolling = rolling
	}
	return b
}

func cloneLedgerEntry(l ledgerEntry) ledgerEntry {
	l.At = cloneTime(l.At)
	l.Budgets = slices.Clone(l.Budgets)
	l.Usage = maps.Clone(l.Usage)
	l.UsageBasis = maps.Clone(l.UsageBasis)
	return l
}

func clonePriceBook(p PriceBook) PriceBook {
	p.Prices = slices.Clone(p.Prices)
	p.Discounts = slices.Clone(p.Discounts)
	for i := range p.Discounts {
		p.Discounts[i] = cloneDiscount(p.Discounts[i])
	}
	return p
}

func cloneScope(s Scope) Scope {
	if s.Group != nil {
		g := *s.Group
		s.Group = &g
	}
	return s
}

func clonePolicy(p Policy) Policy {
	p.EffectiveAt = cloneTime(p.EffectiveAt)
	p.ExpiresAt = cloneTime(p.ExpiresAt)
	p.Meters = maps.Clone(p.Meters)
	if p.PriceBooks != nil {
		pbs := make([]PriceBook, len(p.PriceBooks))
		for i, pb := range p.PriceBooks {
			pbs[i] = clonePriceBook(pb)
		}
		p.PriceBooks = pbs
	}
	if p.Accounts != nil {
		accs := make([]Account, len(p.Accounts))
		for i, acc := range p.Accounts {
			if acc.Eligible != nil {
				el := make([]Eligibility, len(acc.Eligible))
				for j, e := range acc.Eligible {
					if e.Group != nil {
						g := *e.Group
						e.Group = &g
					}
					el[j] = e
				}
				acc.Eligible = el
			}
			accs[i] = acc
		}
		p.Accounts = accs
	}
	p.Budgets = clonePolicyBudgets(p.Budgets)
	if p.Rates != nil {
		rates := make([]RateRule, len(p.Rates))
		for i, r := range p.Rates {
			r.Scope = cloneScope(r.Scope)
			rates[i] = r
		}
		p.Rates = rates
	}
	if p.Concurrency != nil {
		conc := make([]ConcurrencyRule, len(p.Concurrency))
		for i, c := range p.Concurrency {
			c.Scope = cloneScope(c.Scope)
			conc[i] = c
		}
		p.Concurrency = conc
	}
	p.Sharing = slices.Clone(p.Sharing)
	if p.Organization != nil {
		org := *p.Organization
		org.Period = clonePeriod(org.Period)
		p.Organization = &org
	}
	return p
}

func clonePolicyBudgets(in []BudgetRule) []BudgetRule {
	if in == nil {
		return nil
	}
	out := make([]BudgetRule, len(in))
	for i, b := range in {
		b.Scope = cloneScope(b.Scope)
		b.Period = clonePeriod(b.Period)
		if b.Population != nil {
			pop := *b.Population
			pop.ObservedAt = cloneTime(pop.ObservedAt)
			b.Population = &pop
		}
		out[i] = b
	}
	return out
}
