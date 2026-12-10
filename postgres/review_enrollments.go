package postgres

import (
	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) ReviewEnrollments(subject, school, course, term, after string, limit, through int) ([]c.Enrollment, error) {
	rows, err := t.q.ListReviewEnrollments(t.ctx, db.ListReviewEnrollmentsParams{
		Subject:   subject,
		SchoolID:  school,
		ProjectID: course,
		Column4:   term,
		Column5:   after,
		Limit:     int32(limit),
		Column7:   int32(through),
		Column8:   int32(c.FirstTermOrderKeyFor(t.ctx)),
	})
	return decodeMany[c.Enrollment](rows, err)
}
