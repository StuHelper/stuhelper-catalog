package catalog

import (
	"context"
	"slices"
)

type SummaryAliasTransaction interface {
	SummaryAliases(string, string) (map[string]string, error)
}

// SummaryAliases is an in-process metadata port for owning modules to aggregate
// immutable references after a catalog merge. It exposes no personal evidence.
func (s *Service) SummaryAliases(ctx context.Context, school, kind string) (map[string]string, error) {
	if !ValidID(school) || !slices.Contains([]string{"course", "teacher", "term"}, kind) {
		return nil, ErrInput
	}
	var out map[string]string
	err := s.Repo.Transaction(ctx, func(tx Transaction) error {
		port, ok := tx.(SummaryAliasTransaction)
		if !ok {
			return ErrUnavailable
		}
		var err error
		out, err = port.SummaryAliases(school, kind)
		return err
	})
	return out, err
}

// ResolvePublicBatch resolves current objects and their historical IDs on the
// same catalog snapshot. Missing, inactive and other-school objects are hidden.
func (s *Service) ResolvePublicBatch(ctx context.Context, school, kind string, ids []string) (map[string]Resolution, error) {
	return s.resolveBatch(ctx, school, kind, ids)
}

// AdminResolveTeachers resolves active teachers, including unlisted records, for
// an authorized maintainer. Results are keyed by requested ID. A missing or
// out-of-scope teacher fails the whole batch without returning partial results.
func (s *Service) AdminResolveTeachers(ctx context.Context, p Principal, school string, ids []string) (map[string]Resolution, error) {
	if err := maintainRead(p); err != nil {
		return nil, err
	}
	if !allowed(p, school) {
		return nil, ErrForbidden
	}
	return s.resolveBatch(teacherMaintenanceContext(ctx), school, "teacher", ids)
}

func (s *Service) resolveBatch(ctx context.Context, school, kind string, ids []string) (map[string]Resolution, error) {
	if !ValidID(school) || !slices.Contains([]string{"course", "teacher", "term"}, kind) || len(ids) == 0 || len(ids) > 100 {
		return nil, ErrInput
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for _, id := range ids {
		if !ValidID(id) {
			return nil, ErrInput
		}
	}
	repo, ok := s.Repo.(interface {
		ReadSnapshot(context.Context, func(Transaction) error) error
	})
	if !ok {
		return nil, ErrUnavailable
	}
	out := make(map[string]Resolution, len(ids))
	err := repo.ReadSnapshot(ctx, func(tx Transaction) error {
		objs, err := tx.Lookup(ids)
		if err != nil {
			return err
		}
		if len(objs) != len(ids) {
			return ErrNotFound
		}
		canonical := make([]string, 0, len(objs))
		for _, o := range objs {
			if o.SchoolID != school || o.Kind != kind || o.Inactive {
				return ErrNotFound
			}
			id := o.CanonicalID
			if id == "" {
				id = o.ID
			}
			canonical = append(canonical, id)
		}
		port, ok := tx.(interface {
			AliasesForTargets(string, []string) (map[string][]string, error)
		})
		if !ok {
			return ErrUnavailable
		}
		groups, err := port.AliasesForTargets(school, canonical)
		if err != nil {
			return err
		}
		for i, o := range objs {
			out[o.ID] = Resolution{Object: o, IDs: groups[canonical[i]]}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
