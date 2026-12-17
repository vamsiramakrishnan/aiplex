// Package sandboxplex declares the sandbox service for analyzer tests.
package sandboxplex

type Service struct{}

func (*Service) Apply() (int, error)     { return 0, nil }
func (*Service) SetPolicy() (int, error) { return 0, nil }
