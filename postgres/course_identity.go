package postgres

import (
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) CourseIdentityRecords(ids []string) ([]c.Record, map[string]string, error) {
	rawRows, err := t.q.ListCourseIdentityObjects(t.ctx, ids)
	rows, err := decodeMany[c.Record](rawRows, err)
	if err != nil {
		return nil, nil, err
	}
	rawRedirects, err := t.q.GetCourseIdentityRedirects(t.ctx, ids)
	redirects, err := decodeOne[map[string]string](rawRedirects, err)
	return rows, redirects, err
}

func (t *transaction) RedirectCourses(pairs []c.CourseIdentityMapping, now time.Time, reason string) error {
	data, err := encodeJSON(pairs)
	if err != nil {
		return err
	}
	return safe(t.q.InsertCourseRedirects(t.ctx, db.InsertCourseRedirectsParams{
		Column1: data,
		Column2: reason,
		Column3: ts(now),
	}))
}
