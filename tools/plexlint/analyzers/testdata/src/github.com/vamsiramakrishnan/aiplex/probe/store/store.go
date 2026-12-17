package store

import (
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type embedded interface{ usageledger.Store }

func write(s embedded, tasks a2aprotocol.TaskOwnershipStore) error {
	var _ = (s.Append("r"))             // want `STORE001 handle the durable write error from pkg/usageledger.Append`
	_, _ = s.Put("r")                   // want `STORE001 handle the durable write error from pkg/usageledger.Put`
	_, _ = s.Append("a"), s.Append("b") // want `STORE001` `STORE001`
	s.Append("r")                       // want `STORE001`
	_ = tasks.Bind("owner")             // want `STORE001 confirm task ownership was recorded before returning a task`
	if _, err := s.Put("r"); err != nil {
		return err
	}
	return tasks.Bind("owner")
}
