package payee

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// MaxPatternLength is the most characters that the pattern of a new alias can
// have.
const MaxPatternLength = 255

// matchTypes are the match types that the CHECK of payee_aliases accepts.
var matchTypes = []MatchType{MatchTypeExact, MatchTypeStartsWith, MatchTypeContains, MatchTypeRegex}

// ParseMatchType reads a match type that a user typed. Letter case does not
// matter, and "starts-with" is the same as "starts_with".
func ParseMatchType(s string) (MatchType, error) {
	mt := MatchType(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "-", "_"))
	if slices.Contains(matchTypes, mt) {
		return mt, nil
	}
	return "", matchTypeError(s)
}

// matchTypeError is the error for a text that is not a match type.
func matchTypeError(s string) error {
	return fmt.Errorf("invalid match type %q: valid types are exact, starts-with, contains, regex", s)
}

// DisplayName is the match type as the commands write it.
func (mt MatchType) DisplayName() string {
	return strings.ReplaceAll(string(mt), "_", "-")
}

// AliasTakenError is returned when an alias with the same match type and the
// same pattern (see Alias.samePattern) is on file.
type AliasTakenError struct {
	Pattern   string
	MatchType MatchType
	PayeeName string // the payee that has the alias
}

func (e *AliasTakenError) Error() string {
	return fmt.Sprintf("payee %q already has the alias %q (%s)", e.PayeeName, e.Pattern, e.MatchType.DisplayName())
}

// AliasIsPayeeNameError is returned for an exact alias whose pattern is the
// name of another payee. ResolvePayee looks for a name before an alias, so the
// text of the pattern would always give the other payee.
type AliasIsPayeeNameError struct {
	Pattern string
}

func (e *AliasIsPayeeNameError) Error() string {
	return fmt.Sprintf("%q is the name of another payee: a payee's name comes before an alias, so an exact alias for it has no effect", e.Pattern)
}

// newValidAlias makes an alias. It removes the spaces that keep a pattern from
// ever matching, because ResolvePayee matches a name without the spaces around
// it: those on both sides of an exact pattern, and those before a starts_with
// pattern. The other spaces are part of the pattern: "AB " to start with does
// not match "ABC".
func newValidAlias(payeeID types.ID, pattern string, mt MatchType) (*Alias, error) {
	switch mt {
	case MatchTypeExact:
		pattern = strings.TrimSpace(pattern)
	case MatchTypeStartsWith:
		pattern = strings.TrimLeftFunc(pattern, unicode.IsSpace)
	}
	a := &Alias{BaseModel: types.NewBaseModel(), PayeeID: payeeID, Pattern: pattern, MatchType: mt}
	if errs := a.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid alias: %w", errs)
	}
	return a, nil
}

// Validate validates the alias and returns any validation errors.
func (a *Alias) Validate() types.ValidationErrors {
	v := types.NewValidator()
	v.RequiredString("pattern", a.Pattern)
	v.MaxLength("pattern", a.Pattern, MaxPatternLength)
	errs := v.Errors()

	// Not ParseMatchType: it also accepts other spellings, such as "REGEX",
	// that the column does not, and that the checks of a pattern do not know.
	if !slices.Contains(matchTypes, a.MatchType) {
		errs.Add("match_type", matchTypeError(string(a.MatchType)).Error())
	}
	if a.MatchType == MatchTypeRegex {
		if _, err := regexp.Compile(a.Pattern); err != nil {
			errs.Add("pattern", err.Error())
		}
	}
	return errs
}

// samePattern tells whether both aliases match the same names by the same
// rule: the match type is the same, and so is the pattern as
// MatchesCaseInsensitive compares it. Text ignores letter case. The pattern of
// a regex must be equal, because letter case can change what it means (\d and
// \D).
func (a *Alias) samePattern(b *Alias) bool {
	if a.MatchType != b.MatchType {
		return false
	}
	if a.MatchType == MatchTypeRegex {
		return a.Pattern == b.Pattern
	}
	// As the matcher does it: strings.EqualFold makes more letters equal.
	lowerA, lowerB := strings.ToLower(a.Pattern), strings.ToLower(b.Pattern)
	return lowerA == lowerB
}

// AddAlias stores a new alias of the payee. It refuses a pattern that is blank
// or too long, a regex that does not compile, a pattern that an alias on file
// has (AliasTakenError), and an exact pattern that is the name of another
// payee (AliasIsPayeeNameError).
func (s *Service) AddAlias(ctx context.Context, payeeID types.ID, pattern string, mt MatchType) (*Alias, error) {
	alias, err := newValidAlias(payeeID, pattern, mt)
	if err != nil {
		return nil, err
	}
	err = s.runInTx(ctx, func(b *Service) error {
		if _, err := b.repo.GetByID(ctx, payeeID); err != nil {
			return err
		}
		if err := b.repo.checkAliasFree(ctx, alias); err != nil {
			return err
		}
		return b.repo.createAlias(ctx, alias)
	})
	if err != nil {
		return nil, err
	}
	return alias, nil
}

// ListAliases returns all aliases in the order in which an import tries them,
// so the first one that matches a name gives the payee.
func (s *Service) ListAliases(ctx context.Context) ([]*Alias, error) {
	return s.repo.listAllAliases(ctx)
}

// DeleteAlias deletes an alias and returns it.
func (s *Service) DeleteAlias(ctx context.Context, id types.ID) (*Alias, error) {
	var deleted *Alias
	err := s.runInTx(ctx, func(b *Service) error {
		aliases, err := b.repo.listAllAliases(ctx)
		if err != nil {
			return err
		}
		for _, a := range aliases {
			if a.ID == id {
				deleted = a
				return b.repo.deleteAlias(ctx, id)
			}
		}
		return &dberrors.NotFoundError{Entity: "alias", ID: id.String()}
	})
	if err != nil {
		return nil, err
	}
	return deleted, nil
}

// checkAliasFree returns the error for an alias that another alias, or the
// name of another payee, leaves with no effect.
func (r *Repository) checkAliasFree(ctx context.Context, alias *Alias) error {
	aliases, err := r.listAllAliases(ctx)
	if err != nil {
		return err
	}
	for _, other := range aliases {
		if !alias.samePattern(other) {
			continue
		}
		owner := other.PayeeID.String()
		p, err := r.GetByID(ctx, other.PayeeID)
		if err == nil {
			owner = p.Name
		} else if _, missing := errors.AsType[*dberrors.NotFoundError](err); !missing {
			return err
		}
		return &AliasTakenError{Pattern: other.Pattern, MatchType: other.MatchType, PayeeName: owner}
	}

	if alias.MatchType != MatchTypeExact {
		return nil
	}
	named, err := r.GetByName(ctx, alias.Pattern)
	if err != nil {
		if _, missing := errors.AsType[*dberrors.NotFoundError](err); missing {
			return nil
		}
		return err
	}
	if named.ID != alias.PayeeID {
		return &AliasIsPayeeNameError{Pattern: alias.Pattern}
	}
	return nil
}

// createAlias inserts an alias row.
func (r *Repository) createAlias(ctx context.Context, a *Alias) error {
	_, err := r.q().ExecContext(ctx,
		`INSERT INTO payee_aliases (id, payee_id, pattern, match_type, created_at) VALUES (?, ?, ?, ?, ?)`,
		a.ID, a.PayeeID, a.Pattern, a.MatchType, a.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create alias: %w", err)
	}
	return nil
}

// deleteAlias deletes an alias row.
func (r *Repository) deleteAlias(ctx context.Context, id types.ID) error {
	if _, err := r.q().ExecContext(ctx, `DELETE FROM payee_aliases WHERE id = CAST(? AS UUID)`, id.String()); err != nil {
		return fmt.Errorf("failed to delete alias: %w", err)
	}
	return nil
}
