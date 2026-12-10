package postgres

import (
	"context"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) SaveRecentCourse(owner string, object c.Object, now time.Time) error {
	if err := t.Lock("recent-courses:" + owner); err != nil {
		return err
	}
	id := object.ID
	if object.CanonicalID != "" {
		id = object.CanonicalID
	}
	current, err := t.PublicObject(id)
	if err != nil {
		return err
	}
	if current.Inactive || current.Kind != "course" || current.SchoolID != object.SchoolID {
		return c.ErrForbidden
	}
	if current.CanonicalID != "" {
		id = current.CanonicalID
	}
	// Store only the account partition, course identifier and visit time. There
	// is no body, source address, user agent, session or duplicate event history.
	if err = t.q.UpsertRecentCourse(t.ctx, db.UpsertRecentCourseParams{
		Owner:     owner,
		CourseID:  id,
		VisitedAt: ts(now),
	}); err != nil {
		return safe(err)
	}
	return safe(t.q.PruneOwnerRecentCourses(t.ctx, db.PruneOwnerRecentCoursesParams{
		Owner:     owner,
		VisitedAt: ts(now.Add(-c.RecentCourseRetention)),
		CourseID:  id,
	}))
}

func (t *transaction) RecentCourses(owner, school string, now time.Time) ([]c.RecentCourse, error) {
	cutoff := ts(now.Add(-c.RecentCourseRetention))
	if t.projectionRead {
		rows, err := t.q.ListRecentCoursesProjected(t.ctx, db.ListRecentCoursesProjectedParams{
			Owner:     owner,
			SchoolID:  school,
			VisitedAt: cutoff,
		})
		return decodeMany[c.RecentCourse](rows, err)
	}
	rows, err := t.q.ListRecentCoursesSource(t.ctx, db.ListRecentCoursesSourceParams{
		Owner:     owner,
		SchoolID:  school,
		VisitedAt: cutoff,
	})
	return decodeMany[c.RecentCourse](rows, err)
}

func (t *transaction) ClearRecentCourses(owner string) error {
	if err := t.Lock("recent-courses:" + owner); err != nil {
		return err
	}
	return safe(t.q.ClearRecentCourses(t.ctx, owner))
}

func (r *Repository) PruneRecentCourses(ctx context.Context, now time.Time, limit int) (int64, error) {
	if now.IsZero() || limit < 1 || limit > 1000 {
		return 0, c.ErrInput
	}
	n, err := db.New(r.Pool).PruneRecentCourses(ctx, db.PruneRecentCoursesParams{
		VisitedAt: ts(now.Add(-c.RecentCourseRetention)),
		Limit:     int32(limit),
	})
	return n, safe(err)
}
