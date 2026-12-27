package db

import "context"

// aroundTxKey is the context key of AroundTx.
type aroundTxKey struct{}

// AroundTx returns a context in which each WithTx runs its work through around,
// in the same transaction. around must call work once, and return its error.
//
// The undo of the TUI records with it which rows an action changes. Each write
// of a service opens its own transaction with WithTx, so this one place sees
// them all, and the services need no second form for undo. An error of around
// rolls back the work too, so an action that cannot be recorded does not run.
func AroundTx(ctx context.Context, around func(ctx context.Context, tx Queryer, work func() error) error) context.Context {
	return context.WithValue(ctx, aroundTxKey{}, around)
}

// aroundTx returns fn as WithTx runs it in ctx (see AroundTx).
func aroundTx(ctx context.Context, fn func(tx Queryer) error) func(tx Queryer) error {
	around, ok := ctx.Value(aroundTxKey{}).(func(context.Context, Queryer, func() error) error)
	if !ok {
		return fn
	}
	return func(tx Queryer) error {
		return around(ctx, tx, func() error { return fn(tx) })
	}
}
