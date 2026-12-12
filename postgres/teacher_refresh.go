package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (t *transaction) BeginTeacherRefreshSnapshot() error {
	return safe(t.q.SetTxRepeatableRead(t.ctx))
}

// Maintenance fields live in the task receipt. Existing Admin clients
// validate the exact public refresh response shape.
type storedTeacherRefresh struct {
	c.TeacherRefreshRun
	BodyImageQuotaExceeded *bool                       `json:"body_image_quota_exceeded,omitempty"`
	FailureDiagnostic      *c.TeacherRefreshDiagnostic `json:"failure_diagnostic,omitempty"`
	ScheduleRevision       int64                       `json:"schedule_revision,omitempty"`
}

func (v storedTeacherRefresh) run() c.TeacherRefreshRun {
	v.TeacherRefreshRun.ScheduleRevision = v.ScheduleRevision
	if v.BodyImageQuotaExceeded != nil {
		v.TeacherRefreshRun.BodyImageQuotaKnown = true
		v.TeacherRefreshRun.BodyImageQuotaExceeded = *v.BodyImageQuotaExceeded
	}
	if v.FailureDiagnostic != nil && v.FailureDiagnostic.Valid() {
		v.TeacherRefreshRun.FailureDiagnostic = v.FailureDiagnostic
	}
	return v.TeacherRefreshRun
}

func (t *transaction) TeacherRefresh(id string) (c.TeacherRefreshRun, error) {
	raw, err := t.q.GetTeacherRefreshByID(t.ctx, id)
	v, err := decodeOne[storedTeacherRefresh](raw, err)
	return v.run(), err
}

func (t *transaction) TeacherRefreshLatest(school string) (*c.TeacherRefreshRun, error) {
	raw, err := t.q.GetLatestTeacherRefresh(t.ctx, school)
	v, e := decodeOne[storedTeacherRefresh](raw, err)
	if errors.Is(e, c.ErrNotFound) {
		return nil, nil
	}
	run := v.run()
	return &run, e
}

func (t *transaction) LastTeacherRefreshBodyImageQuota(school string) (*c.TeacherRefreshRun, error) {
	raw, err := t.q.GetLastTeacherRefreshBodyImageQuota(t.ctx, school)
	v, err := decodeOne[storedTeacherRefresh](raw, err)
	if errors.Is(err, c.ErrNotFound) {
		return nil, nil
	}
	run := v.run()
	return &run, err
}

func (t *transaction) ActiveTeacherRefresh() (*c.TeacherRefreshRun, error) {
	raw, err := t.q.GetActiveTeacherRefresh(t.ctx)
	v, e := decodeOne[storedTeacherRefresh](raw, err)
	if errors.Is(e, c.ErrNotFound) {
		return nil, nil
	}
	run := v.run()
	return &run, e
}

func (t *transaction) SaveTeacherRefresh(v c.TeacherRefreshRun) error {
	// Refuse unbounded task history growth. Existing results and audit records are
	// retained; capacity maintenance is explicit rather than deleting history.
	full, e := t.q.IsTeacherRefreshQueueFull(t.ctx, v.ID)
	if e != nil {
		return safe(e)
	}
	if full {
		return c.ErrUnavailable
	}
	stored := storedTeacherRefresh{
		TeacherRefreshRun: v,
		FailureDiagnostic: v.FailureDiagnostic,
		ScheduleRevision:  v.ScheduleRevision,
	}
	if v.BodyImageQuotaKnown || v.BodyImageQuotaExceeded {
		stored.BodyImageQuotaExceeded = &v.BodyImageQuotaExceeded
	}
	encoded, err := encodeJSON(stored)
	if err != nil {
		return err
	}
	return safe(t.q.UpsertTeacherRefreshRun(t.ctx, db.UpsertTeacherRefreshRunParams{
		ID:          v.ID,
		SchoolID:    v.SchoolID,
		Status:      v.Status,
		RequestedAt: ts(v.RequestedAt),
		Data:        encoded,
	}))
}

func (t *transaction) TeacherMarkCounts(school string) (c.TeacherDirectoryResult, error) {
	return t.directoryCounts(school)
}

func (t *transaction) ReplaceTeacherUnmatched(v c.TeacherUnmatchedSnapshot) error {
	data, e := json.Marshal(v.Items)
	if e != nil {
		return c.ErrInput
	}
	row, e := t.q.GetTeacherUnmatchedSnapshotDigestCheck(t.ctx, db.GetTeacherUnmatchedSnapshotDigestCheckParams{
		SchoolID: v.SchoolID,
		Column2:  data,
	})
	if e == nil {
		if row.Revision > v.Revision || row.Revision == v.Revision && !row.Same {
			return c.ErrConflict
		}
		if row.Revision == v.Revision {
			return nil
		}
	} else if !errors.Is(e, pgx.ErrNoRows) {
		return safe(e)
	}
	if e = t.q.DeleteTeacherUnmatchedSites(t.ctx, v.SchoolID); e != nil {
		return safe(e)
	}
	if e = t.q.InsertTeacherUnmatchedSites(t.ctx, db.InsertTeacherUnmatchedSitesParams{
		SchoolID: v.SchoolID,
		Column2:  data,
	}); e != nil {
		return safe(e)
	}
	return safe(t.q.UpsertTeacherUnmatchedSnapshot(t.ctx, db.UpsertTeacherUnmatchedSnapshotParams{
		SchoolID:   v.SchoolID,
		Revision:   v.Revision,
		ObservedAt: ts(v.ObservedAt),
		Column4:    data,
	}))
}

func (t *transaction) SearchTeacherUnmatched(school, reason, query, after string, limit int) (c.UnmatchedTeacherSitePage, error) {
	out := c.UnmatchedTeacherSitePage{Items: []c.UnmatchedTeacherSite{}, ReasonCounts: map[string]int64{}}
	meta, e := t.q.GetTeacherUnmatchedSnapshotMeta(t.ctx, school)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, nil
	}
	if e != nil {
		return out, safe(e)
	}
	out.Revision = meta.Revision
	if meta.ObservedAt.Valid {
		t := meta.ObservedAt.Time.UTC()
		out.ObservedAt = &t
	}
	raw, e := t.q.GetTeacherUnmatchedReasonCounts(t.ctx, school)
	if e != nil {
		return out, safe(e)
	}
	if json.Unmarshal(raw, &out.ReasonCounts) != nil {
		return out, c.ErrUnavailable
	}
	if query == "" {
		for key, count := range out.ReasonCounts {
			if reason == "" || reason == key {
				out.Total += count
			}
		}
		rawItems, e := t.q.ListTeacherUnmatchedSitesNoQuery(t.ctx, db.ListTeacherUnmatchedSitesNoQueryParams{
			SchoolID: school,
			Column2:  reason,
			Column3:  after,
			Limit:    int32(limit),
		})
		out.Items, e = decodeMany[c.UnmatchedTeacherSite](rawItems, e)
		return out, e
	}
	out.Total, e = t.q.CountTeacherUnmatchedSitesWithQuery(t.ctx, db.CountTeacherUnmatchedSitesWithQueryParams{
		SchoolID: school,
		Column2:  reason,
		Column3:  query,
	})
	if e != nil {
		return out, safe(e)
	}
	rawItems, e := t.q.ListTeacherUnmatchedSitesWithQuery(t.ctx, db.ListTeacherUnmatchedSitesWithQueryParams{
		SchoolID: school,
		Column2:  reason,
		Column3:  query,
		Column4:  after,
		Limit:    int32(limit),
	})
	out.Items, e = decodeMany[c.UnmatchedTeacherSite](rawItems, e)
	return out, e
}

func (t *transaction) RecordTeacherRefreshAudit(v c.Event) error { return t.recordAudit(v) }

func (r *Repository) PruneTeacherRefreshRuns(ctx context.Context, before time.Time, limit int) (int64, error) {
	if before.IsZero() || limit < 1 || limit > 1000 {
		return 0, c.ErrInput
	}
	n, err := db.New(r.Pool).PruneTeacherRefreshRuns(ctx, db.PruneTeacherRefreshRunsParams{
		RequestedAt: ts(before),
		Limit:       int32(limit),
	})
	return n, safe(err)
}
