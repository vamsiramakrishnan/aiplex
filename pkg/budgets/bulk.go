package budgets

// BulkRow is what tells one row of a bulk adjustment from another: its scope,
// in one spelling, and the entry_id that the request gives it.
type BulkRow struct {
	Scope   string
	EntryID string
}

// RepeatedBulkRows returns the rows for a scope that an earlier row is for,
// each with the number of that row. They are taken for a slip in the file and
// must not be applied. Two top-ups with an entry_id each are two approvals for
// one person, and both count.
func RepeatedBulkRows(mode string, rows []BulkRow) map[int]int {
	repeated := map[int]int{}
	seen := make(map[BulkRow]int, len(rows))
	for i, row := range rows {
		if row.Scope == "" {
			continue // refused for itself
		}
		scope := BulkRow{Scope: row.Scope}
		earlier, found := seen[scope]
		if !found {
			seen[scope] = i
		} else if mode == AdjustmentModeTopUp && row.EntryID != "" && rows[earlier].EntryID != "" {
			earlier, found = seen[row]
		}
		if found {
			repeated[i] = earlier
			continue
		}
		seen[row] = i
	}
	return repeated
}
