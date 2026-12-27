package db

import "context"

// detached is the context of the work of this package that must run to its
// end: a close, a reconnect, a checkpoint, the check of a backup file, and the
// setup of a new connection. A cancel in the middle of it could leave the
// handle closed or a copy half made, so these functions take no ctx.
//
// It is the only root context below the entry points (see the guard test in
// internal/app).
func detached() context.Context { return context.Background() }
