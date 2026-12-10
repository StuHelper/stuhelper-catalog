package postgres

import (
	"context"
	"errors"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (t *transaction) RecordProjectionAudit(v c.Event) error {
	return t.recordAudit(v)
}

func (t *transaction) expireProjectionRebuild(school string, now time.Time) (*c.ProjectionRebuildRun, error) {
	raw, err := t.q.GetActiveProjectionRebuildRun(t.ctx, school)
	v, err := decodeOne[c.ProjectionRebuildRun](raw, err)
	if errors.Is(err, c.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if now.Before(v.DeadlineAt) {
		return &v, nil
	}
	v.Status = "timed_out"
	v.FailureReason = "timeout"
	v.FinishedAt = &now
	if v.StartedAt != nil {
		v.DurationMS = max(0, now.Sub(*v.StartedAt).Milliseconds())
	}
	encoded, err := encodeJSON(v)
	if err != nil {
		return nil, err
	}
	if err := t.q.UpdateProjectionRebuildRun(t.ctx, db.UpdateProjectionRebuildRunParams{
		ID:     v.ID,
		Status: v.Status,
		Data:   encoded,
	}); err != nil {
		return nil, safe(err)
	}
	if err := t.recordAudit(c.Event{
		ID:       "projection-timeout:" + v.ID,
		Subject:  v.ID,
		Type:     "catalog.directory-projection.finished.v1",
		SchoolID: school,
		Actor:    "urn:stuhelper:maintenance:directory-projection",
		Result:   "failed",
		Time:     now,
	}); err != nil {
		return nil, err
	}
	return nil, nil
}

func (t *transaction) ExpireDirectoryRebuildIfNeeded(school string, now time.Time) error {
	expired, err := t.q.HasExpiredProjectionRebuildRun(t.ctx, db.HasExpiredProjectionRebuildRunParams{
		SchoolID: school,
		Column2:  ts(now),
	})
	if err != nil {
		return safe(err)
	}
	if !expired {
		return nil
	}
	if err := t.Lock("projection-rebuild:" + school); err != nil {
		return err
	}
	_, err = t.expireProjectionRebuild(school, now)
	return err
}

func (t *transaction) DirectoryProjectionStatus(school string, _ time.Time) (c.DirectoryProjectionStatus, error) {
	var out c.DirectoryProjectionStatus
	if err := t.q.SetTxRepeatableRead(t.ctx); err != nil {
		return out, safe(err)
	}
	exists, err := t.q.HasActiveSchoolObject(t.ctx, school)
	if err != nil {
		return out, safe(err)
	}
	if !exists {
		return out, c.ErrNotFound
	}
	out.SourceRevision, err = t.q.GetDirectoryRevision(t.ctx)
	if err != nil {
		return out, safe(err)
	}
	report, err := t.DirectoryProjection(school)
	if err == nil {
		out.Published = &report
		out.PublishedRevision, err = t.q.GetProjectionGenerationSourceRevision(t.ctx, report.Version)
		if err != nil {
			return out, safe(err)
		}
	} else if !errors.Is(err, c.ErrNotFound) {
		return out, err
	}
	if out.SourceRevision > out.PublishedRevision {
		out.SourceRevisionLag = out.SourceRevision - out.PublishedRevision
	}
	failure, err := t.q.GetProjectionFailure(t.ctx, school)
	if err == nil {
		out.LatestFailure = &c.ProjectionFailure{Reason: failure.Reason, FailedAt: failure.FailedAt.Time.UTC()}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return out, safe(err)
	}
	rawLatest, err := t.q.GetLatestProjectionRebuildRun(t.ctx, school)
	latest, err := decodeOne[c.ProjectionRebuildRun](rawLatest, err)
	if err == nil {
		out.LatestRun = &latest
	} else if !errors.Is(err, c.ErrNotFound) {
		return out, err
	}
	out.PendingRebuild, err = t.q.HasPendingProjectionRebuild(t.ctx, school)
	if err != nil {
		return out, safe(err)
	}
	return out, nil
}

func (t *transaction) QueueDirectoryRebuild(run c.ProjectionRebuildRun, policyDigest, _ string, now time.Time) (c.ProjectionRebuildRun, error) {
	if err := t.Lock("projection-rebuild:" + run.SchoolID); err != nil {
		return c.ProjectionRebuildRun{}, err
	}
	active, err := t.expireProjectionRebuild(run.SchoolID, now)
	if err != nil {
		return c.ProjectionRebuildRun{}, err
	}
	existingRow, err := t.q.GetProjectionRebuildRunByID(t.ctx, run.ID)
	if err == nil {
		prior, decErr := decodeOne[c.ProjectionRebuildRun](existingRow.Data, nil)
		if decErr != nil {
			return c.ProjectionRebuildRun{}, decErr
		}
		if existingRow.PolicyDigest != policyDigest {
			return c.ProjectionRebuildRun{}, c.ErrConflict
		}
		return prior, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return c.ProjectionRebuildRun{}, safe(err)
	}
	exists, err := t.q.HasActiveSchoolObject(t.ctx, run.SchoolID)
	if err != nil {
		return c.ProjectionRebuildRun{}, safe(err)
	}
	if !exists {
		return c.ProjectionRebuildRun{}, c.ErrNotFound
	}
	fenced, err := t.q.HasProjectionImportFenced(t.ctx, run.SchoolID)
	if err != nil {
		return c.ProjectionRebuildRun{}, safe(err)
	}
	if active != nil || fenced {
		return c.ProjectionRebuildRun{}, c.ErrConflict
	}
	full, err := t.q.IsProjectionRebuildQueueFull(t.ctx)
	if err != nil {
		return c.ProjectionRebuildRun{}, safe(err)
	}
	if full {
		return c.ProjectionRebuildRun{}, c.ErrUnavailable
	}
	encoded, err := encodeJSON(run)
	if err != nil {
		return c.ProjectionRebuildRun{}, err
	}
	if err := t.q.InsertProjectionRebuildRun(t.ctx, db.InsertProjectionRebuildRunParams{
		ID:           run.ID,
		SchoolID:     run.SchoolID,
		Status:       run.Status,
		RequestedAt:  ts(run.RequestedAt),
		PolicyDigest: policyDigest,
		Data:         encoded,
	}); err != nil {
		return c.ProjectionRebuildRun{}, safe(err)
	}
	if err := t.q.NotifyChannelPayload(t.ctx, db.NotifyChannelPayloadParams{
		Column1: c.ProjectionChannel,
		Column2: run.SchoolID,
	}); err != nil {
		return c.ProjectionRebuildRun{}, safe(err)
	}
	return run, nil
}

func (t *transaction) ClaimDirectoryRebuild(school, actor string, now time.Time) (*c.ProjectionRebuildRun, error) {
	if err := t.Lock("projection-rebuild:" + school); err != nil {
		return nil, err
	}
	active, err := t.expireProjectionRebuild(school, now)
	if err != nil || active == nil || active.Status != "queued" {
		return nil, err
	}
	active.Status = "running"
	active.StartedAt = &now
	encoded, err := encodeJSON(*active)
	if err != nil {
		return nil, err
	}
	if err := t.q.UpdateProjectionRebuildRun(t.ctx, db.UpdateProjectionRebuildRunParams{
		ID:     active.ID,
		Status: active.Status,
		Data:   encoded,
	}); err != nil {
		return nil, safe(err)
	}
	if err := t.recordAudit(c.Event{
		ID:       "projection-claim:" + active.ID,
		Subject:  active.ID,
		Type:     "catalog.directory-projection.started.v1",
		SchoolID: school,
		Actor:    actor,
		Result:   "success",
		Time:     now,
	}); err != nil {
		return nil, err
	}
	return active, nil
}

func (t *transaction) FinishDirectoryRebuild(id string, version *int64, failureReason, actor string, now time.Time) (c.ProjectionRebuildRun, error) {
	row, err := t.q.GetProjectionRebuildRunByID(t.ctx, id)
	run, err := decodeOne[c.ProjectionRebuildRun](row.Data, err)
	if err != nil {
		return c.ProjectionRebuildRun{}, err
	}
	if err := t.Lock("projection-rebuild:" + run.SchoolID); err != nil {
		return c.ProjectionRebuildRun{}, err
	}
	row, err = t.q.GetProjectionRebuildRunByID(t.ctx, id)
	run, err = decodeOne[c.ProjectionRebuildRun](row.Data, err)
	if err != nil {
		return c.ProjectionRebuildRun{}, err
	}
	if run.Status == "timed_out" && failureReason != "" {
		return run, nil
	}
	if run.Status != "running" {
		return c.ProjectionRebuildRun{}, c.ErrConflict
	}
	if failureReason == "" && !now.Before(run.DeadlineAt) {
		return c.ProjectionRebuildRun{}, context.DeadlineExceeded
	}
	run.FinishedAt = &now
	if run.StartedAt != nil {
		run.DurationMS = max(0, now.Sub(*run.StartedAt).Milliseconds())
	}
	run.Version = version
	run.FailureReason = failureReason
	run.Status = "succeeded"
	auditResult := "success"
	if failureReason != "" {
		run.Status = "failed"
		auditResult = "failed"
		if failureReason == "timeout" || failureReason == "build_timeout" {
			run.Status = "timed_out"
		}
	}
	encoded, err := encodeJSON(run)
	if err != nil {
		return c.ProjectionRebuildRun{}, err
	}
	if err := t.q.UpdateProjectionRebuildRun(t.ctx, db.UpdateProjectionRebuildRunParams{
		ID:     run.ID,
		Status: run.Status,
		Data:   encoded,
	}); err != nil {
		return c.ProjectionRebuildRun{}, safe(err)
	}
	if err := t.recordAudit(c.Event{
		ID:       "projection-finish:" + run.ID,
		Subject:  run.ID,
		Type:     "catalog.directory-projection.finished.v1",
		SchoolID: run.SchoolID,
		Actor:    actor,
		Result:   auditResult,
		Time:     now,
	}); err != nil {
		return c.ProjectionRebuildRun{}, err
	}
	return run, nil
}

func (t *transaction) PendingProjectionUpdatedAt(school string) (*time.Time, error) {
	updated, err := t.q.GetPendingProjectionUpdatedAt(t.ctx, school)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, safe(err)
	}
	u := updated.Time.UTC()
	return &u, nil
}

func (t *transaction) ClearPendingProjection(school string, upTo time.Time) error {
	return safe(t.q.ClearPendingProjection(t.ctx, db.ClearPendingProjectionParams{
		SchoolID:  school,
		UpdatedAt: ts(upTo),
	}))
}

func (t *transaction) markProjectionPending(school string) error {
	published, err := t.q.HasProjectionHead(t.ctx, school)
	if err != nil {
		return safe(err)
	}
	if !published {
		return nil
	}
	if err := t.q.UpsertProjectionPending(t.ctx, school); err != nil {
		return safe(err)
	}
	return safe(t.q.NotifyChannelPayload(t.ctx, db.NotifyChannelPayloadParams{
		Column1: c.ProjectionChannel,
		Column2: school,
	}))
}
