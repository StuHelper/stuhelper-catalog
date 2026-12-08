package catalog

import (
	"context"
	"time"
)

// AdvanceConfiguredProjection commits at most one stage of the school's build.
// The bootstrap policy is used until the school has a published projection.
// An unpublished generation is resumable across workers.
// A zero version indicates that a stale draft was discarded.
func (s *Service) AdvanceConfiguredProjection(ctx context.Context, p Principal, school string, bootstrapPolicy DirectoryPolicy) (version int64, step int, done bool, err error) {
	if p.Subject == "" {
		return 0, 0, false, ErrUnauthenticated
	}
	if !p.CanMaintain || !allowed(p, school) {
		return 0, 0, false, ErrForbidden
	}
	if !ValidID(school) || !bootstrapPolicy.Valid() {
		return 0, 0, false, ErrInput
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if s.Policies != nil {
		year, season, orderKey, pErr := s.StartTermCutoff(call, school)
		if pErr != nil {
			return 0, 0, false, pErr
		}
		call = WithFirstTermCutoff(call, year, season, orderKey)
	}
	err = s.Repo.Transaction(call, func(tx Transaction) error {
		port, ok := tx.(interface {
			AdvanceConfiguredProjection(string, DirectoryPolicy, time.Time, string) (int64, int, bool, error)
		})
		if !ok {
			return ErrUnavailable
		}
		var e error
		version, step, done, e = port.AdvanceConfiguredProjection(school, bootstrapPolicy, s.now(), p.Subject)
		return e
	})
	return
}

// ConfiguredProjectionCurrent checks the published format and any unfinished
// work to supersede, without updating the policy or source terms.
func (s *Service) ConfiguredProjectionCurrent(ctx context.Context, p Principal, school string, bootstrapPolicy DirectoryPolicy) (current bool, err error) {
	if p.Subject == "" {
		return false, ErrUnauthenticated
	}
	if !p.CanMaintain || !allowed(p, school) {
		return false, ErrForbidden
	}
	if !ValidID(school) || !bootstrapPolicy.Valid() {
		return false, ErrInput
	}
	err = s.Repo.Transaction(ctx, func(tx Transaction) error {
		port, ok := tx.(interface {
			ConfiguredProjectionCurrent(string) (bool, error)
		})
		if !ok {
			return ErrUnavailable
		}
		var e error
		current, e = port.ConfiguredProjectionCurrent(school)
		return e
	})
	return
}
