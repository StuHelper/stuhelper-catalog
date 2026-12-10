package postgres

import (
	"encoding/json"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) TeacherRefreshSchedule(school string) (c.TeacherRefreshSchedule, error) {
	row, err := t.q.GetTeacherRefreshSchedule(t.ctx, school)
	if err != nil {
		return c.TeacherRefreshSchedule{}, safe(err)
	}
	out := c.TeacherRefreshSchedule{Revision: row.Revision}
	if row.UpdatedAt.Valid {
		u := row.UpdatedAt.Time.UTC()
		out.UpdatedAt = &u
	}
	if err := json.Unmarshal(row.Policy, &out.Policy); err != nil {
		return c.TeacherRefreshSchedule{}, c.ErrUnavailable
	}
	return out, nil
}

func (t *transaction) SaveTeacherRefreshSchedule(school string, plan c.TeacherRefreshSchedule) error {
	policy, err := encodeJSON(plan.Policy)
	if err != nil {
		return err
	}
	written, err := t.q.SaveTeacherRefreshSchedule(t.ctx, db.SaveTeacherRefreshScheduleParams{
		ID:        school,
		Revision:  plan.Revision,
		UpdatedAt: tsPtr(plan.UpdatedAt),
		Column4:   policy,
	})
	return teacherHomepageRowsResult(written, err)
}

func (t *transaction) TeacherRefreshScheduledSince(school string, month time.Time) (bool, error) {
	exists, err := t.q.HasTeacherRefreshScheduledInMonth(t.ctx, db.HasTeacherRefreshScheduledInMonthParams{
		SchoolID:      school,
		RequestedAt:   ts(month),
		RequestedAt_2: ts(month.AddDate(0, 1, 0)),
	})
	return exists, safe(err)
}
