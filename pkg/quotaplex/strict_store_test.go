package quotaplex

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// strictStore is a memory store that holds keyed transitions to their footprint. A
// database would still serve a record that the footprint does not name, but with
// another round trip during which every other call of the tenant may wait. Only
// administration, which is rare, may do that, and whoever needs a record that can
// only be found through another one: those kinds are in except.
type strictStore struct {
	*MemoryStore
	except []string
}

// The loans of a budget are found through its index, and only if it has any.
func strictly(store *MemoryStore, except ...string) strictStore {
	return strictStore{store, append(except, loanIndexKind, loanKind, loanLedgerKind)}
}

func (s strictStore) UpdateKeys(ctx context.Context, tenant string, footprint Footprint, fn func(Tx) error) error {
	if slices.ContainsFunc(footprint.Own, func(key Key) bool { return key.Kind == administrationKind }) {
		return s.Update(ctx, tenant, fn)
	}
	return s.Update(ctx, tenant, func(tx Tx) error {
		return fn(strictTx{Tx: tx, written: slices.Concat(footprint.Shared, footprint.Own), read: footprint.keys(), except: s.except})
	})
}

type strictTx struct {
	Tx
	written, read []Key
	except        []string
}

func (tx strictTx) check(allowed []Key, keys ...Key) error {
	for _, key := range keys {
		if !slices.Contains(allowed, key) && !slices.Contains(tx.except, key.Kind) {
			return fmt.Errorf("the footprint does not name %v", key)
		}
	}
	return nil
}

func (tx strictTx) Prefetch(keys []Key) error {
	if err := tx.check(tx.read, keys...); err != nil {
		return err
	}
	return tx.Tx.Prefetch(keys)
}

func (tx strictTx) Get(kind, id string, out any) error {
	if err := tx.check(tx.read, Key{Kind: kind, ID: id}); err != nil {
		return err
	}
	return tx.Tx.Get(kind, id, out)
}

func (tx strictTx) Put(kind, id string, value any) error {
	if err := tx.check(tx.written, Key{Kind: kind, ID: id}); err != nil {
		return err
	}
	return tx.Tx.Put(kind, id, value)
}

func (tx strictTx) Create(kind, id string, value any) error {
	if err := tx.check(tx.written, Key{Kind: kind, ID: id}); err != nil {
		return err
	}
	return tx.Tx.Create(kind, id, value)
}

func (tx strictTx) Delete(kind, id string) error {
	if err := tx.check(tx.written, Key{Kind: kind, ID: id}); err != nil {
		return err
	}
	return tx.Tx.Delete(kind, id)
}

func (strictTx) List(kind string) ([]Record, error) {
	return nil, fmt.Errorf("a keyed transition cannot list %s records", kind)
}

func (strictTx) Scan(kind, _ string, _ int) ([]Record, error) {
	return nil, fmt.Errorf("a keyed transition cannot scan %s records", kind)
}

func TestStrictStoreHoldsTransitionsToTheirFootprint(t *testing.T) {
	shared, own, reference, other := Key{"budget", "b"}, Key{"attempt", "a"}, Key{"policy", "p"}, Key{"attempt", "other"}
	footprint := Footprint{Shared: []Key{shared}, Own: []Key{own}, Reference: []Key{reference}}
	store := strictly(NewMemoryStore(), "exempt")
	for name, test := range map[string]struct {
		use func(Tx) error
		ok  bool
	}{
		"named records":     {func(tx Tx) error { return put(tx, shared, own) }, true},
		"an exempt kind":    {func(tx Tx) error { return put(tx, Key{"exempt", "x"}) }, true},
		"another record":    {func(tx Tx) error { return put(tx, other) }, false},
		"a read of another": {func(tx Tx) error { return tx.Prefetch([]Key{own, other}) }, false},
		"a written policy":  {func(tx Tx) error { return put(tx, reference) }, false},
		"a range":           {func(tx Tx) error { _, err := tx.Scan("attempt", "", 1); return err }, false},
	} {
		if err := store.UpdateKeys(t.Context(), "tenant", footprint, test.use); (err == nil) != test.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func put(tx Tx, keys ...Key) error {
	for _, key := range keys {
		if err := tx.Put(key.Kind, key.ID, "value"); err != nil {
			return err
		}
	}
	return nil
}
