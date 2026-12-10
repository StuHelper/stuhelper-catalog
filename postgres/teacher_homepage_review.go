package postgres

import (
	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

type teacherReviewPage[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Revision int64 `json:"revision"`
}

func (t *transaction) ReadTeacherSiteReviews(q c.TeacherReviewQuery) (c.TeacherSiteReviewPage, error) {
	// A removed site is still reviewable while an effective decision exists.
	// Only the selected page fetches profile text and expands candidate IDs.
	raw, err := t.q.ReadTeacherSiteReviewsPage(t.ctx, db.ReadTeacherSiteReviewsPageParams{
		SchoolID: q.SchoolID,
		Column2:  q.Status,
		Column3:  q.Query,
		Column4:  q.After,
		Column5:  int32(q.Limit),
	})
	result, err := decodeOne[teacherReviewPage[c.TeacherSiteReview]](raw, err)
	return c.TeacherSiteReviewPage{Items: result.Items, Total: result.Total, Revision: result.Revision}, err
}

func (t *transaction) ReadTeacherReviews(q c.TeacherReviewQuery) (c.TeacherReviewPage, error) {
	raw, err := t.q.ReadTeacherReviewsPage(t.ctx, db.ReadTeacherReviewsPageParams{
		SchoolID: q.SchoolID,
		Column2:  q.Status,
		Column3:  q.Query,
		Column4:  q.After,
		Column5:  int32(q.Limit),
	})
	result, err := decodeOne[teacherReviewPage[c.TeacherReview]](raw, err)
	return c.TeacherReviewPage{Items: result.Items, Total: result.Total, Revision: result.Revision}, err
}
