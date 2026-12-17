// Package usageledger declares guarded durable writes for analyzer tests.
package usageledger

type Store interface {
	Append(record string) error
	Put(record string) (int, error)
}
