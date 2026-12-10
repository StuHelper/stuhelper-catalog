package postgres

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	m "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func viewToken(secret []byte, date, actor, kind, id string) string {
	raw, _ := json.Marshal([]string{"catalog.view.v3", date, actor, kind, id})
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(raw)
	return fmt.Sprintf("%x", mac.Sum(nil))
}

// HasRecordedView checks the same daily token used by the insert. An alias
// that changed since the public read must take the locked canonical write path.
func (r *Repository) HasRecordedView(ctx context.Context, actor string, o m.Object, at time.Time) (bool, error) {
	if actor == "" || len(actor) > 2048 || at.IsZero() {
		return false, m.ErrInput
	}
	day := m.ActivityDate(at)
	date := day.Format(time.DateOnly)
	q := db.New(r.Pool)
	secret, err := q.GetViewDayKey(ctx, pgDate(day))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, safe(err)
	}
	defer clear(secret)
	if len(secret) != 32 {
		return false, m.ErrUnavailable
	}
	token := viewToken(secret, date, actor, o.Kind, o.ID)
	if r.RequireDirectoryProjection && !m.TeacherMaintenanceRead(ctx) {
		exists, err := q.HasRecordedViewProjected(ctx, db.HasRecordedViewProjectedParams{
			Digest:  token,
			Column2: pgDate(day),
			Column3: o.ID,
			Column4: o.SchoolID,
		})
		return exists, safe(err)
	}
	exists, err := q.HasRecordedViewSource(ctx, db.HasRecordedViewSourceParams{
		Digest:  token,
		Column2: pgDate(day),
		Column3: o.ID,
	})
	return exists, safe(err)
}

func (t *transaction) RecordView(actor string, o m.Object, at time.Time) (bool, error) {
	if actor == "" || len(actor) > 2048 || at.IsZero() {
		return false, m.ErrInput
	}
	var canonical string
	var e error
	if t.projectionRead {
		canonical, e = t.q.CanonicalProjectedID(t.ctx, db.CanonicalProjectedIDParams{Column1: o.SchoolID, Column2: o.ID})
	} else {
		canonical, e = t.q.CanonicalID(t.ctx, o.ID)
	}
	if e != nil {
		return false, safe(e)
	}
	o.ID = canonical
	// Mutations lock source rows before publishing a new projection head.
	// Synthetic directory objects have only the head to lock.
	_, lockErr := t.q.LockObjectForShare(t.ctx, o.ID)
	if lockErr != nil && !errors.Is(lockErr, pgx.ErrNoRows) {
		return false, safe(lockErr)
	}
	if t.projectionRead {
		if _, err := t.q.LockProjectionHeadForShare(t.ctx, o.SchoolID); err != nil {
			return false, safe(err)
		}
	} else if errors.Is(lockErr, pgx.ErrNoRows) {
		if _, err := t.q.LockProjectedVisibleObjectForShare(t.ctx, db.LockProjectedVisibleObjectForShareParams{
			SchoolID: o.SchoolID,
			ID:       o.ID,
		}); err != nil {
			return false, safe(err)
		}
	}
	current, e := t.PublicObject(o.ID)
	if !t.projectionRead && errors.Is(e, m.ErrNotFound) {
		current, e = t.projectedObject(o.ID)
	}
	if e != nil {
		return false, e
	}
	if current.Inactive || current.CanonicalID != "" || current.ID != o.ID || current.Kind != o.Kind || current.SchoolID != o.SchoolID || (o.Kind != "course" && o.Kind != "teacher") {
		return false, m.ErrForbidden
	}
	day := m.ActivityDate(at)
	date := day.Format(time.DateOnly)
	if e = t.q.AdvisoryLockShared(t.ctx, "catalog:view-retention"); e != nil {
		return false, safe(e)
	}
	before, e := t.q.GetViewRetentionBeforeDay(t.ctx)
	if e != nil {
		return false, safe(e)
	}
	if day.Before(m.ActivityDate(before.Time)) {
		return false, m.ErrInput
	}
	secret, e := t.viewDayKey(day)
	if e != nil {
		return false, e
	}
	defer clear(secret)
	key := viewToken(secret, date, actor, o.Kind, o.ID)
	n, e := t.q.InsertViewDedup(t.ctx, db.InsertViewDedupParams{Digest: key, Column2: pgDate(day)})
	if e != nil {
		return false, safe(e)
	}
	if n == 0 {
		return false, nil
	}
	e = t.changeActivity(o.Kind, o.ID, o.SchoolID, day, 1, 0, nil, at)
	return e == nil, e
}

// Keep only the current Beijing day's opaque tokens. Cleaning never changes counts.
func (r *Repository) PruneViewDedup(ctx context.Context, now time.Time, limit int) (int64, error) {
	if now.IsZero() || limit < 1 || limit > 1000 {
		return 0, m.ErrInput
	}
	before := pgDate(m.ActivityDate(now))
	tx, e := r.Pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return 0, safe(e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if e = q.AdvisoryLock(ctx, "catalog:view-retention"); e != nil {
		return 0, safe(e)
	}
	if e = q.AdvanceViewRetention(ctx, before); e != nil {
		return 0, safe(e)
	}
	n, e := q.PruneViewDedup(ctx, db.PruneViewDedupParams{Column1: before, Limit: int32(limit)})
	if e != nil {
		return 0, safe(e)
	}
	return n, safe(tx.Commit(ctx))
}

func (t *transaction) viewDayKey(day time.Time) ([]byte, error) {
	d := pgDate(day)
	key, err := t.q.GetViewDayKey(t.ctx, d)
	if errors.Is(err, pgx.ErrNoRows) {
		generated := make([]byte, 32)
		if _, err := rand.Read(generated); err != nil {
			return nil, m.ErrUnavailable
		}
		defer clear(generated)
		key, err = t.q.UpsertViewDayKey(t.ctx, db.UpsertViewDayKeyParams{Column1: d, Key: generated})
	}
	if err != nil {
		return nil, safe(err)
	}
	if len(key) != 32 {
		clear(key)
		return nil, m.ErrUnavailable
	}
	return key, nil
}

// Day keys cannot identify a user or object. Removing an old key also prevents
// linkage of any expired tokens still awaiting the bounded maintenance sweep.
func (r *Repository) PruneViewKeys(ctx context.Context, now time.Time, limit int) (int64, error) {
	if now.IsZero() || limit < 1 || limit > 1000 {
		return 0, m.ErrInput
	}
	n, err := db.New(r.Pool).PruneViewKeys(ctx, db.PruneViewKeysParams{
		Column1: pgDate(m.ActivityDate(now)),
		Limit:   int32(limit),
	})
	return n, safe(err)
}

func (t *transaction) syncActivityVisibility(o m.Object) error {
	if o.Kind != "course" && o.Kind != "teacher" {
		return nil
	}
	canonical, e := t.q.CanonicalID(t.ctx, o.ID)
	if e != nil {
		return safe(e)
	}
	visible := !o.Inactive && canonical == o.ID
	// Work in bounded batches; row locks and business writes share this transaction.
	after := ""
	for {
		items, e := t.q.ListActivityBucketsVisibilityMismatch(t.ctx, db.ListActivityBucketsVisibilityMismatchParams{
			Kind:     o.Kind,
			TargetID: o.ID,
			Column3:  visible,
			Column4:  after,
		})
		if e != nil {
			return safe(e)
		}
		if len(items) == 0 {
			return nil
		}
		for _, v := range items {
			if e = t.changeActivity(o.Kind, o.ID, o.SchoolID, v.Day.Time, 0, 0, &visible, o.UpdatedAt); e != nil {
				return e
			}
			after = v.ID
		}
	}
}

func (t *transaction) syncProjectedActivityVisibility(school string, version int64, at time.Time) error {
	after := ""
	for {
		items, err := t.q.ListProjectedActivityVisibilityMismatch(t.ctx, db.ListProjectedActivityVisibilityMismatchParams{
			SchoolID: school,
			Version:  version,
			Column3:  after,
		})
		if err != nil {
			return safe(err)
		}
		if len(items) == 0 {
			return nil
		}
		for _, v := range items {
			vis := v.TargetVisible
			if err = t.changeActivity(v.Kind, v.TargetID, school, v.Day.Time, 0, 0, &vis, at); err != nil {
				return err
			}
			after = v.ID
		}
	}
}

func (t *transaction) syncTeacherActivityVisibility(school string, ids []string, at time.Time) error {
	after := ""
	for {
		if ids == nil {
			items, err := t.q.ListTeacherActivityVisibilityMismatchAll(t.ctx, db.ListTeacherActivityVisibilityMismatchAllParams{
				SchoolID: school,
				Column2:  after,
			})
			if err != nil {
				return safe(err)
			}
			if len(items) == 0 {
				return nil
			}
			for _, v := range items {
				vis := v.TargetVisible
				if err = t.changeActivity("teacher", v.TargetID, school, v.Day.Time, 0, 0, &vis, at); err != nil {
					return err
				}
				after = v.ID
			}
			continue
		}
		items, err := t.q.ListTeacherActivityVisibilityMismatchByIDs(t.ctx, db.ListTeacherActivityVisibilityMismatchByIDsParams{
			SchoolID: school,
			Column2:  after,
			Column3:  ids,
		})
		if err != nil {
			return safe(err)
		}
		if len(items) == 0 {
			return nil
		}
		for _, v := range items {
			vis := v.TargetVisible
			if err = t.changeActivity("teacher", v.TargetID, school, v.Day.Time, 0, 0, &vis, at); err != nil {
				return err
			}
			after = v.ID
		}
	}
}
