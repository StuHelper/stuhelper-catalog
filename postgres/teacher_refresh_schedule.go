package postgres

import (
	"encoding/json"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
)

const teacherRefreshScheduleSchool = ` FROM catalog.objects o
 LEFT JOIN catalog.teacher_refresh_schedules saved ON saved.school_id=o.id
 WHERE o.id=$1 AND o.kind='school' AND o.id=catalog.canonical(o.id)
 AND NOT COALESCE((o.data->'object'->>'inactive')::boolean,false)`

func (t *transaction) TeacherRefreshSchedule(school string) (c.TeacherRefreshSchedule, error) {
	var out c.TeacherRefreshSchedule
	var policy []byte
	err := t.tx.QueryRowContext(t.ctx, `SELECT COALESCE(saved.revision,0),saved.updated_at,COALESCE(saved.policy,'{}'::jsonb)`+teacherRefreshScheduleSchool,
		school).Scan(&out.Revision, &out.UpdatedAt, &policy)
	if err != nil {
		return out, safe(err)
	}
	if err := json.Unmarshal(policy, &out.Policy); err != nil {
		return c.TeacherRefreshSchedule{}, c.ErrUnavailable
	}
	return out, nil
}

func (t *transaction) SaveTeacherRefreshSchedule(school string, plan c.TeacherRefreshSchedule) error {
	policy, err := json.Marshal(plan.Policy)
	if err != nil {
		return c.ErrInput
	}
	res, err := t.tx.ExecContext(t.ctx, `INSERT INTO catalog.teacher_refresh_schedules AS current (school_id,revision,updated_at,policy)
 SELECT o.id,$2,$3,$4::jsonb`+teacherRefreshScheduleSchool+` AND COALESCE(saved.revision,0)=$2::bigint-1
 ON CONFLICT (school_id) DO UPDATE SET revision=excluded.revision,updated_at=excluded.updated_at,policy=excluded.policy
 WHERE current.revision=excluded.revision-1`, school, plan.Revision, plan.UpdatedAt, string(policy))
	return teacherHomepageWriteResult(res, err)
}

func (t *transaction) TeacherRefreshScheduledSince(school string, month time.Time) (bool, error) {
	var exists bool
	err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM catalog.teacher_refresh_runs
 WHERE school_id=$1 AND requested_at>=$2 AND requested_at<$3 AND data->>'trigger'='scheduled')`, school, month, month.AddDate(0, 1, 0)).Scan(&exists)
	return exists, safe(err)
}
