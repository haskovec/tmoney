package db

import "context"

// aroundTxKey is the context key of AroundTx.
type aroundTxKey struct{}

// Around runs the work of one WithTx in its transaction. It must call work once,
// and return its error. WithTx calls saved, when it is not nil, after the
// commit: a transaction that does not commit saved nothing.
type Around func(ctx context.Context, tx Queryer, work func() error) (saved func(), err error)

// AroundTx returns a context in which each WithTx runs its work through around.
//
// The undo of the TUI records with it which rows an action changes. Each write
// of a service opens its own transaction with WithTx, so this one place sees
// them all, and the services need no second form for undo. An error of around
// rolls back the work too, so an action that cannot be recorded does not run.
func AroundTx(ctx context.Context, around Around) context.Context {
	return context.WithValue(ctx, aroundTxKey{}, around)
}
