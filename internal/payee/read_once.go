package payee

import (
	"context"
	"strings"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// payeeLists holds the payees and the aliases as one read of each gave them.
type payeeLists struct {
	byID    map[types.ID]*Payee // nil until the first read with no error
	byName  map[string][]*Payee // by the name without the spaces around it, in name order
	aliases []*Alias            // nil until the first read with no error
}

// ReadOnce returns a copy of the repository whose GetByID, GetByName and
// FindPayeeByPattern read all payees and aliases at the first call that needs
// them and then answer from memory. It is for a caller that only reads and asks
// for a payee many times, as the import preview does for each row. The copy
// does not see a later write, so make a new one for each run. One goroutine at
// a time can use it.
//
// WithTx on the copy gives a repository that reads the database each time.
func (r *Repository) ReadOnce() *Repository {
	c := *r
	c.once = &payeeLists{}
	return &c
}

// loadPayees reads the payees into the lists, if they are not there.
func (r *Repository) loadPayees(ctx context.Context) error {
	if r.once.byID != nil {
		return nil
	}
	all, err := r.List(ctx)
	if err != nil {
		return err
	}
	r.once.byName = make(map[string][]*Payee, len(all))
	r.once.byID = make(map[types.ID]*Payee, len(all))
	for _, p := range all {
		name := strings.TrimSpace(p.Name)
		r.once.byName[name] = append(r.once.byName[name], p)
		r.once.byID[p.ID] = p
	}
	return nil
}

// findByID is GetByID from the lists.
func (r *Repository) findByID(ctx context.Context, id types.ID) (*Payee, error) {
	if err := r.loadPayees(ctx); err != nil {
		return nil, err
	}
	found, ok := r.once.byID[id]
	if !ok {
		return nil, &dberrors.NotFoundError{Entity: "payee", ID: id.String()}
	}
	p := *found
	return &p, nil
}

// findByName is GetByName from the lists, for a name that is not blank. It
// picks from two or more payees as the ORDER BY of GetByName does.
func (r *Repository) findByName(ctx context.Context, name, trimmed string) (*Payee, error) {
	if err := r.loadPayees(ctx); err != nil {
		return nil, err
	}
	same := r.once.byName[trimmed]
	if len(same) == 0 {
		return nil, &dberrors.NotFoundError{Entity: "payee", ID: name}
	}
	best := same[0]
	for _, p := range same {
		if p.Name == name {
			best = p
			break
		}
		if p.Name == trimmed {
			best = p
		}
	}
	p := *best
	return &p, nil
}

// ReadOnce returns a copy of the service on Repository.ReadOnce.
func (s *Service) ReadOnce() *Service {
	c := *s
	c.repo = s.repo.ReadOnce()
	return &c
}
