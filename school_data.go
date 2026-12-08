package catalog

import (
	"context"
	"errors"
)

type SchoolDataScope struct {
	Fence               string
	SchoolID            string
	ThroughTermOrderKey int
}

// SchoolDataAccess holds the owner's authorization for the duration of read.
// Implementations serialize changes with the callback and supply the school
// and its inclusive term limit.
type SchoolDataAccess interface {
	WithSchoolData(context.Context, string, func(context.Context, SchoolDataScope) error) error
}

type schoolDataScopeKey struct{}

func enrollmentTermLimit(ctx context.Context) int {
	through, _ := ctx.Value(schoolDataScopeKey{}).(int)
	return through
}

func withSchoolData[T any](s *Service, ctx context.Context, p Principal, school, term string, read func(context.Context, string) (T, error)) (T, error) {
	return withPreparedSchoolData(s, ctx, p, school, term, nil, read)
}

// Only public catalog work may run between the two grant checks. Personal
// sources and writes remain in the final serialized callback.
func withPreparedSchoolData[T any](s *Service, ctx context.Context, p Principal, school, term string, prepare func(context.Context, string) error, read func(context.Context, string) (T, error)) (T, error) {
	var zero, result T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if p.Subject == "" {
		return zero, ErrUnauthenticated
	}
	if s.SchoolDataAccess == nil {
		return zero, ErrForbidden
	}
	checkPublic := func(ctx context.Context, scope SchoolDataScope) error {
		_, _, floor, err := s.StartTermCutoff(ctx, scope.SchoolID)
		if err != nil {
			return err
		}
		ctx = WithFirstTermOrderKey(ctx, floor)
		if term != "" {
			if !ValidID(term) {
				return ErrInput
			}
			if err := s.Repo.Transaction(ctx, func(tx Transaction) error {
				order, err := tx.SchoolTermOrder(scope.SchoolID, term)
				if errors.Is(err, ErrNotFound) || err == nil && (order < floor || order > scope.ThroughTermOrderKey) {
					return ErrForbidden
				}
				return err
			}); err != nil {
				return err
			}
		}
		if prepare != nil {
			return prepare(ctx, scope.SchoolID)
		}
		return nil
	}
	readPersonal := func(ctx context.Context, scope SchoolDataScope) error {
		_, _, floor, err := s.StartTermCutoff(ctx, scope.SchoolID)
		if err != nil {
			return err
		}
		result, err = read(WithFirstTermOrderKey(context.WithValue(ctx, schoolDataScopeKey{}, scope.ThroughTermOrderKey), floor), scope.SchoolID)
		return err
	}
	var pending SchoolDataScope
	err := s.SchoolDataAccess.WithSchoolData(ctx, p.Subject, func(authorized context.Context, scope SchoolDataScope) error {
		_, _, floor, err := s.StartTermCutoff(authorized, scope.SchoolID)
		if err != nil {
			return err
		}
		if !ValidID(scope.SchoolID) || school != "" && school != scope.SchoolID || scope.ThroughTermOrderKey < floor || scope.ThroughTermOrderKey > 22003 || scope.ThroughTermOrderKey%10 < 1 || scope.ThroughTermOrderKey%10 > 3 {
			return ErrForbidden
		}
		if scope.Fence != "" && (term != "" || prepare != nil) {
			pending = scope
			return nil
		}
		if e := checkPublic(authorized, scope); e != nil {
			return e
		}
		return readPersonal(authorized, scope)
	})
	if err != nil {
		return zero, err
	}
	if pending.Fence != "" {
		if err = checkPublic(ctx, pending); err != nil {
			return zero, err
		}
		err = s.SchoolDataAccess.WithSchoolData(ctx, p.Subject, func(authorized context.Context, current SchoolDataScope) error {
			if current != pending {
				return ErrForbidden
			}
			return readPersonal(authorized, current)
		})
		if err != nil {
			return zero, err
		}
	}
	return result, nil
}
