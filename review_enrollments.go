package catalog

import (
	"cmp"
	"context"
	"errors"
)

// ReviewEnrollmentTransaction resolves a projected target from the requester's
// original enrollment. The source course, term and class must all agree.
type ReviewEnrollmentTransaction interface {
	ReviewEnrollments(subject, school, course, term, after string, limit, through int) ([]Enrollment, error)
}

func (s *Service) ReviewEnrollments(ctx context.Context, p Principal, course, term, after string, limit int) ([]Enrollment, error) {
	if limit < 1 || limit > 100 {
		return nil, ErrInput
	}
	return s.scopedReviewEnrollments(ctx, p, course, term, after, limit, false)
}

// ReviewEnrollmentSnapshot reads the entire matching set from one refresh and
// one enrollment query. A missing source or an oversized result is inconclusive.
func (s *Service) ReviewEnrollmentSnapshot(ctx context.Context, p Principal, course, term string) ([]Enrollment, error) {
	return s.scopedReviewEnrollments(ctx, p, course, term, "", 1001, true)
}

func (s *Service) scopedReviewEnrollments(ctx context.Context, p Principal, course, term, after string, limit int, snapshot bool) ([]Enrollment, error) {
	var target Object
	prepare := func(ctx context.Context, school string) error {
		if !ValidID(course) || (after != "" && !ValidID(after)) {
			return ErrInput
		}
		var err error
		target, err = s.Get(ctx, course)
		if err != nil {
			return err
		}
		if target.SchoolID != school {
			return ErrForbidden
		}
		if target.Kind != "course" {
			return ErrNotFound
		}
		return nil
	}
	return withPreparedSchoolData(s, ctx, p, "", term, prepare, func(ctx context.Context, school string) ([]Enrollment, error) {
		if snapshot && s.EnrollmentSource == nil {
			return nil, ErrUnavailable
		}
		if err := s.refreshOwn(ctx, p, school); err != nil {
			return nil, err
		}
		var out []Enrollment
		err := s.Repo.Transaction(ctx, func(t Transaction) error {
			var err error
			if target.CourseType != "sports_project" {
				out, err = t.Enrollments(p.Subject, school, course, term, after, limit, enrollmentTermLimit(ctx))
				return err
			}
			port, ok := t.(ReviewEnrollmentTransaction)
			if !ok {
				return ErrUnavailable
			}
			out, err = port.ReviewEnrollments(p.Subject, school, target.ID, term, after, limit, enrollmentTermLimit(ctx))
			return err
		})
		if snapshot && len(out) > 1000 {
			return nil, ErrUnavailable
		}
		return out, err
	})
}

const maxReviewCandidates = 1000

var ErrTermBeforeStart = errors.New("term_before_start")

// ReviewTerm resolves the trusted term reference used to validate review input.
// Source order distinguishes an earlier term from a missing term, even when
// the published directory already excludes the earlier term.
func (s *Service) ReviewTerm(ctx context.Context, id string) (Object, error) {
	if !ValidID(id) {
		return Object{}, ErrInput
	}
	var result Object
	err := s.Repo.Transaction(ctx, func(tx Transaction) error {
		term, err := tx.PublicObject(id)
		if errors.Is(err, ErrNotFound) {
			record, readErr := tx.Object(id)
			term, err = record.Object, readErr
		}
		if err != nil {
			return err
		}
		if term.Kind != "term" {
			return ErrNotFound
		}
		_, _, floor, err := s.StartTermCutoff(ctx, term.SchoolID)
		if err != nil {
			return err
		}
		order, err := tx.SchoolTermOrder(term.SchoolID, term.ID)
		if err != nil {
			return err
		}
		if order > 0 && order < floor {
			return ErrTermBeforeStart
		}
		if order == 0 {
			return ErrNotFound
		}
		term.TermOrderKey = order
		result = term
		return nil
	})
	return result, err
}

// CourseOfferingTerms returns the current public offering terms in directory order.
func (s *Service) CourseOfferingTerms(ctx context.Context, course string) ([]Object, error) {
	if !ValidID(course) {
		return nil, ErrInput
	}
	var target Object
	err := s.Repo.Transaction(ctx, func(tx Transaction) error {
		var e error
		target, e = tx.PublicObject(course)
		return e
	})
	if err != nil {
		return nil, err
	}
	if target.Kind != "course" || target.Inactive {
		return nil, ErrNotFound
	}
	_, _, floor, err := s.StartTermCutoff(ctx, target.SchoolID)
	if err != nil {
		return nil, err
	}
	var terms []Object
	err = s.Repo.Transaction(WithFirstTermOrderKey(ctx, floor), func(tx Transaction) error {
		var e error
		terms, e = tx.List(Filter{Kind: "term", SchoolID: target.SchoolID,
			CourseID: cmp.Or(target.CanonicalID, target.ID), Limit: maxReviewCandidates})
		return e
	})
	if len(terms) > maxReviewCandidates {
		return nil, ErrUnavailable
	}
	return terms, err
}

// CourseTermTeachers reads current public teachers for a visible offering term.
func (s *Service) CourseTermTeachers(ctx context.Context, course, term string) ([]string, error) {
	if !ValidID(course) || !ValidID(term) {
		return nil, ErrInput
	}
	var target, period Object
	err := s.Repo.Transaction(ctx, func(tx Transaction) error {
		var e error
		target, e = tx.PublicObject(course)
		if e != nil {
			return e
		}
		period, e = tx.PublicObject(term)
		return e
	})
	if err != nil {
		return nil, err
	}
	if target.Kind != "course" || period.Kind != "term" || target.SchoolID != period.SchoolID || target.Inactive || period.Inactive {
		return nil, ErrInput
	}
	_, _, floor, err := s.StartTermCutoff(ctx, target.SchoolID)
	if err != nil {
		return nil, err
	}
	course = cmp.Or(target.CanonicalID, target.ID)
	term = cmp.Or(period.CanonicalID, period.ID)
	var ids []string
	err = s.Repo.Transaction(WithFirstTermOrderKey(ctx, floor), func(tx Transaction) error {
		terms, err := tx.List(Filter{Kind: "term", SchoolID: target.SchoolID, CourseID: course, IDs: []string{term}, Limit: 1})
		if err != nil {
			return err
		}
		if len(terms) == 0 {
			return ErrInput
		}
		items, err := tx.List(Filter{Kind: "teacher", SchoolID: target.SchoolID, CourseID: course, TermID: term, Limit: maxReviewCandidates})
		if err != nil {
			return err
		}
		if len(items) > maxReviewCandidates {
			return ErrUnavailable
		}
		ids = make([]string, 0, len(items))
		for _, teacher := range items {
			ids = append(ids, teacher.ID)
		}
		return nil
	})
	return ids, err
}
