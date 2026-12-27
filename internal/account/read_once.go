package account

import (
	"context"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// accountList holds the accounts as one read gave them.
type accountList struct {
	byID   map[types.ID]*Account // nil until the first read with no error
	byName map[string]*Account
}

// ReadOnce returns a copy of the repository whose GetByID and GetByName read
// all accounts at the first call and then answer from memory. It is for a
// caller that only reads and asks for the same accounts many times, as the
// import preview does for each row. The copy does not see a later write, so
// make a new one for each run. One goroutine at a time can use it.
//
// WithTx on the copy gives a repository that reads the database each time.
func (r *Repository) ReadOnce() *Repository {
	c := *r
	c.once = &accountList{}
	return &c
}

// find gives a copy of the account that get finds in the list, which it reads
// first when it is not read yet. id is the ID or the name, for the error.
func (r *Repository) find(ctx context.Context, id string, get func(*accountList) *Account) (*Account, error) {
	if r.once.byID == nil {
		all, err := r.List(ctx, false)
		if err != nil {
			return nil, err
		}
		r.once.byName = make(map[string]*Account, len(all))
		r.once.byID = make(map[types.ID]*Account, len(all))
		for _, a := range all {
			r.once.byName[a.Name] = a
			r.once.byID[a.ID] = a
		}
	}
	found := get(r.once)
	if found == nil {
		return nil, &dberrors.NotFoundError{Entity: "account", ID: id}
	}
	acct := *found
	return &acct, nil
}

// ReadOnce returns a copy of the service on Repository.ReadOnce.
func (s *Service) ReadOnce() *Service {
	c := *s
	c.repo = s.repo.ReadOnce()
	return &c
}
