package postgres

import (
	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) OwnReviewCandidates(owner, school string, through int) ([]c.ReviewCourseCandidate, error) {
	if t.projectionRead {
		rawRows, err := t.q.ListOwnReviewCandidatesProjected(t.ctx, db.ListOwnReviewCandidatesProjectedParams{
			Subject:  owner,
			SchoolID: school,
			Column3:  int32(through),
			Column4:  int32(c.FirstTermOrderKeyFor(t.ctx)),
		})
		rows, err := decodeMany[c.ReviewCourseCandidate](rawRows, err)
		if err == nil && len(rows) > 2000 {
			return nil, c.ErrUnavailable
		}
		return rows, err
	}
	rawRows, err := t.q.ListOwnReviewCandidatesSource(t.ctx, db.ListOwnReviewCandidatesSourceParams{
		Subject:  owner,
		SchoolID: school,
		Column3:  int32(through),
		Column4:  int32(c.FirstTermOrderKeyFor(t.ctx)),
	})
	rows, err := decodeMany[c.ReviewCourseCandidate](rawRows, err)
	if err == nil && len(rows) > 2000 {
		return nil, c.ErrUnavailable
	}
	return rows, err
}
