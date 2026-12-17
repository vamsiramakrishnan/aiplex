package analyzers

import (
	"go/ast"
	"go/constant"
	"go/types"
)

const (
	sdkClient = "(*" + module + "sdk/aiplex.Client)."
	service   = "(*" + module + "internal/sandboxplex.Service)."
)

func sandboxTransition(method string) bool {
	switch method {
	case sdkClient + "ActivateSandbox", sdkClient + "RenewSandbox", sdkClient + "CancelSandbox",
		sdkClient + "SettleSandbox", sdkClient + "ReconcileSandboxLease":
		return true
	}
	return false
}

func sandboxWrite(fn *types.Func) bool {
	switch fn.Pkg().Path() {
	case module + "internal/sandboxplex", module + "sdk/aiplex":
		method := fn.FullName()
		switch method {
		case service + "Apply", service + "SetPolicy", sdkClient + "AdmitSandbox",
			sdkClient + "ReserveSandbox", sdkClient + "PutSandboxPolicy":
			return true
		}
		return sandboxTransition(method)
	}
	return false
}

// Transition calls identify an existing lease. Admission and reservation
// instead identify an attempt, and legacy callers may omit ParentGeneration.
func (c *checker) sandboxRequest(fn *types.Func, call *ast.CallExpr) {
	if fn.Pkg().Path() != module+"sdk/aiplex" || !sandboxTransition(fn.FullName()) || len(call.Args) == 0 {
		return
	}
	arg := call.Args[len(call.Args)-1]
	req, ok := c.original(arg).(*ast.CompositeLit)
	if !ok {
		return
	}
	var id, generation bool
	for _, elt := range req.Elts {
		field, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return // Do not guess field positions in an unkeyed request.
		}
		key, ok := field.Key.(*ast.Ident)
		if !ok {
			return
		}
		value := c.info.Types[field.Value].Value
		switch key.Name {
		case "ID":
			id = value == nil || value.Kind() != constant.String || constant.StringVal(value) != ""
		case "Generation":
			generation = value == nil || value.Kind() != constant.Int || constant.Sign(value) > 0
		}
	}
	if !id || !generation {
		c.report(arg.Pos(), "SANDBOX002 pass both the lease ID and its current generation to "+fn.Name())
	}
}
