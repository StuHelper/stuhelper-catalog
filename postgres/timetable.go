package postgres

import (
	"context"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (t *transaction) Timetable(school, term string) (c.Timetable, error) {
	raw, err := t.q.GetTimetable(t.ctx, db.GetTimetableParams{SchoolID: school, TermID: term})
	return decodeOne[c.Timetable](raw, err)
}

func (t *transaction) SaveTimetable(v c.Timetable) error {
	raw, err := encodeJSON(v)
	if err != nil {
		return err
	}
	return safe(t.q.UpsertTimetable(t.ctx, db.UpsertTimetableParams{
		SchoolID: v.SchoolID,
		TermID:   v.TermID,
		Data:     raw,
	}))
}

func (t *transaction) SchoolTermOrder(school, term string) (int, error) {
	order, err := t.q.GetSchoolTermOrder(t.ctx, db.GetSchoolTermOrderParams{
		SchoolID: school,
		Column2:  term,
	})
	return int(order), safe(err)
}

func (t *transaction) SchoolTermPeriods(school string, limit int) ([]c.SchoolTermPeriod, error) {
	rows, err := t.q.ListSchoolTermPeriods(t.ctx, db.ListSchoolTermPeriodsParams{
		SchoolID: school,
		Limit:    int32(limit),
		Column3:  int32(c.FirstTermOrderKeyFor(t.ctx)),
	})
	return decodeMany[c.SchoolTermPeriod](rows, err)
}

// PruneTimetablesBeforeStart is an offline operation for the catalog migration
// identity. A nil expected count performs a read-only inventory.
func (r *Repository) PruneTimetablesBeforeStart(ctx context.Context, school string, expected *int) (out []string, err error) {
	if !c.ValidID(school) || expected != nil && *expected < 0 {
		return nil, c.ErrInput
	}
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead}
	if expected == nil {
		opts.AccessMode = pgx.ReadOnly
	}
	tx, err := r.Pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, safe(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if expected != nil {
		if err := q.AdvisoryLock(ctx, "catalog:"+school); err != nil {
			return nil, safe(err)
		}
	}
	firstKey := int32(c.FirstTermOrderKeyFor(ctx))
	out, err = q.ListTimetablesBeforeStart(ctx, db.ListTimetablesBeforeStartParams{
		SchoolID: school,
		Column2:  firstKey,
	})
	if err != nil {
		return nil, safe(err)
	}
	if out == nil {
		out = []string{}
	}
	if expected != nil {
		if len(out) != *expected {
			return nil, c.ErrConflict
		}
		deleted, err := q.DeleteTimetablesBeforeStart(ctx, db.DeleteTimetablesBeforeStartParams{
			SchoolID: school,
			Column2:  firstKey,
		})
		if err != nil || deleted != int64(len(out)) {
			return nil, c.ErrConflict
		}
	}
	return out, safe(tx.Commit(ctx))
}
