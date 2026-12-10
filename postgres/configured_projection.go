package postgres

import (
	"encoding/json"
	"errors"
	"strconv"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

type projectionInput struct {
	head, revision int64
	format         int
	policy         c.DirectoryPolicy
	cutoffExplicit bool
}

func (t *transaction) projectionInput(school string) (projectionInput, error) {
	var v projectionInput
	row, err := t.q.GetProjectionInput(t.ctx, school)
	if err != nil {
		return v, safe(err)
	}
	v.head = row.Head
	v.format = int(row.FormatVersion)
	v.revision = row.Revision
	if row.Fenced {
		return v, c.ErrConflict
	}
	if v.head != 0 {
		decoded, explicit, _, decErr := decodeHeadPolicy(row.Policy)
		if decErr != nil {
			return v, c.ErrUnavailable
		}
		v.policy = decoded
		v.cutoffExplicit = explicit
	}
	return v, nil
}

func (t *transaction) tryProjectionLock(key string) error {
	locked, err := t.q.TryAdvisoryLock(t.ctx, "catalog:"+key)
	if err != nil {
		return safe(err)
	}
	if !locked {
		return c.ErrConflict
	}
	return nil
}

func (t *transaction) AdvanceConfiguredProjection(school string, bootstrapPolicy c.DirectoryPolicy, at time.Time, actor string) (int64, int, bool, error) {
	if err := t.q.SetProjectionBuildTimeouts(t.ctx); err != nil {
		return 0, 0, false, safe(err)
	}
	if err := t.q.SetLockTimeout1s(t.ctx); err != nil {
		return 0, 0, false, safe(err)
	}
	if err := t.q.SetLocalJitOff(t.ctx); err != nil {
		return 0, 0, false, safe(err)
	}
	if err := t.tryProjectionLock("configured-projection:" + school); err != nil {
		return 0, 0, false, err
	}
	input, err := t.projectionInput(school)
	if err != nil {
		return 0, 0, false, err
	}
	if input.head != 0 && input.format == projectionFormat {
		err := t.q.DeleteDraftProjectionGenerationsBySchool(t.ctx, school)
		return input.head, 0, err == nil, safe(err)
	}
	policy := bootstrapPolicy
	cutoffExplicit := false
	if input.head != 0 {
		policy = input.policy
		cutoffExplicit = input.cutoffExplicit
		if !cutoffExplicit {
			year, season, _, _ := c.FirstTermCutoffFor(t.ctx)
			policy.CutoffYear = year
			policy.CutoffSeason = season
		}
		if !policy.Valid() {
			return 0, 0, false, c.ErrUnavailable
		}
	} else {
		// Initial staged bootstrap uses the caller's policy as display config,
		// bounded below by the school's dynamic start-term policy.
		cutoffExplicit = true
	}
	effectiveCutoff := t.resolveEffectiveProjectionCutoff(policy, cutoffExplicit)
	t.projectionCutoffExplicit = cutoffExplicit
	t.projectionEffectiveCutoff = effectiveCutoff
	draft, err := t.q.GetDraftProjectionGeneration(t.ctx, school)
	var report c.ProjectionReport
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if err = t.tryProjectionLock("projection-build"); err != nil {
			return 0, 0, false, err
		}
		if err = t.ensureMissingTermOrders(school); err != nil {
			return 0, 0, false, err
		}
		step := 0
		report.Policy = policy
		if err = t.newProjectionGeneration(school, &report, at, &step, input.head); err != nil {
			return 0, 0, false, err
		}
		encoded, encErr := encodeJSON(report)
		if encErr != nil {
			return report.Version, 0, false, encErr
		}
		err = t.q.UpdateProjectionGenerationReport(t.ctx, db.UpdateProjectionGenerationReportParams{
			Version: report.Version,
			Report:  encoded,
		})
		return report.Version, 0, false, safe(err)
	case err != nil:
		return 0, 0, false, safe(err)
	}
	version := draft.Version
	var base int64
	if draft.BuildBase != nil {
		base = *draft.BuildBase
	}
	revision := draft.SourceRevision
	format := int(draft.FormatVersion)
	var step int
	if draft.BuildStep != nil {
		step = int(*draft.BuildStep)
	}
	if json.Unmarshal(draft.Report, &report) != nil || report.Version != version {
		return version, step, false, c.ErrUnavailable
	}
	_, _, draftEffectiveCutoff, decErr := decodeHeadPolicy(draft.Policy)
	if decErr != nil {
		return version, step, false, c.ErrUnavailable
	}
	if draftEffectiveCutoff == 0 {
		draftEffectiveCutoff = c.TermOrderKey(report.Policy.CutoffYear, report.Policy.CutoffSeason)
	}
	if input.revision != revision || input.head != base || format != projectionFormat || !policy.Equal(report.Policy) || draftEffectiveCutoff != effectiveCutoff {
		err = t.q.DeleteDraftProjectionGenerationByVersion(t.ctx, version)
		return 0, 0, false, safe(err)
	}
	if step < 0 || step > projectionStepCount+1 {
		return version, step, false, c.ErrUnavailable
	}
	t.projectionAttempt = school
	switch {
	case step < projectionStepCount:
		err = t.buildProjectionStep(school, &report, step)
	case step == projectionStepCount:
		err = t.prepareProjection(school, &report)
	default:
		// Do the large immutable-generation cleanup before attempting the short
		// source/publication fence. A concurrent writer makes this stage retry.
		if err = t.pruneProjection(school, version); err != nil {
			break
		}
		if err = t.tryProjectionLock("projection-build"); err != nil {
			break
		}
		if err = t.tryProjectionLock("projection-source:" + school); err != nil {
			break
		}
		current, e := t.projectionInput(school)
		if e != nil {
			err = e
			break
		}
		if current.head != base || current.revision != revision {
			err = c.ErrConflict
			break
		}
		if err = t.publishProjectionChanges(school, &report, at); err != nil {
			break
		}
		report.DurationMS = at.Sub(report.BuiltAt).Milliseconds()
		if err = t.publishProjectionHead(school, &report); err != nil {
			break
		}
		err = t.Event(c.Event{
			ID:       "configured-projection:" + strconv.FormatInt(version, 10),
			Subject:  "school/" + school,
			Type:     "catalog.directory.rebuilt.v1",
			SchoolID: school,
			Actor:    actor,
			Result:   "success",
			Revision: version,
			Time:     at,
		})
		return version, step + 1, err == nil, err
	}
	if err != nil {
		return version, step, false, err
	}
	step++
	encoded, encErr := encodeJSON(report)
	if encErr != nil {
		return version, step, false, encErr
	}
	nextStep := int32(step)
	err = t.q.UpdateProjectionGenerationStepReport(t.ctx, db.UpdateProjectionGenerationStepReportParams{
		Version:   version,
		BuildStep: &nextStep,
		Report:    encoded,
	})
	return version, step, false, safe(err)
}

func (t *transaction) ConfiguredProjectionCurrent(school string) (bool, error) {
	current, err := t.q.CheckConfiguredProjectionCurrent(t.ctx, db.CheckConfiguredProjectionCurrentParams{
		SchoolID:      school,
		FormatVersion: projectionFormat,
	})
	return current, safe(err)
}
