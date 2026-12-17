package quota

import "github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"

type alias = quotaplex.Engine

func single(q *alias) error {
	q.Abort()         // want `QUOTA002 handle the error from pkg/quotaplex.Abort before continuing`
	_, _ = q.Settle() // want `QUOTA002 handle the error from pkg/quotaplex.Settle`
	_ = q.Abort()     // want `QUOTA002`
	defer q.Abort()   // want `QUOTA002`
	go q.Abort()      // want `QUOTA002`
	settle := q.Settle
	n, _ := settle() // want `QUOTA002`
	_ = n
	_ = (*quotaplex.Engine).Abort(q) // want `QUOTA002`
	_, _ = q.Complete()
	_ = q.Unguarded()
	_ = quotaplex.Admit()
	if _, err := q.Settle(); err != nil {
		return err
	}
	return q.Abort()
}

func values(q *quotaplex.Engine) (int, string, *alias, error) {
	q.Abort() // want `QUOTA002`
	return 0, "", nil, nil
}

type result struct{ n int }

// A struct result has no literal zero value here, so no fix is offered.
func noFix(q *quotaplex.Engine) (result, error) {
	q.Abort() // want `QUOTA002`
	return result{}, nil
}

func noError(q *quotaplex.Engine) {
	q.Abort() // want `QUOTA002`
	func() error {
		q.Abort() // want `QUOTA002`
		return nil
	}()
}
