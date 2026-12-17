// Package quotaplex declares the guarded quota lifecycle for analyzer tests.
package quotaplex

type Engine struct{}

func (*Engine) Settle() (int, error)  { return 0, nil }
func (*Engine) Abort() error          { return nil }
func (*Engine) Complete() (int, bool) { return 0, false }
func (*Engine) Unguarded() error      { return nil }
func Admit() error                    { return nil } // not a method: outside the rule
