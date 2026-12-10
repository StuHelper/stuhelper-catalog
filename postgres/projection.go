package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

const projectionFormat = 2
const projectionStepCount = 22

func (t *transaction) touchProjection(school string) error {
	if t.projectionSchools[school] {
		return nil
	}
	if err := t.Lock("projection-source:" + school); err != nil {
		return err
	}
	permitted, err := t.q.CheckProjectionImportPermitted(t.ctx, db.CheckProjectionImportPermittedParams{
		SchoolID: school,
		Column2:  c.DirectoryImportID(t.ctx),
	})
	if err != nil {
		return safe(err)
	}
	if !permitted {
		return c.ErrConflict
	}
	if t.projectionSchools == nil {
		t.projectionSchools = map[string]bool{}
	}
	t.projectionSchools[school] = true
	return nil
}

func (t *transaction) DirectoryProjection(school string) (c.ProjectionReport, error) {
	raw, err := t.q.GetDirectoryProjectionReport(t.ctx, school)
	return decodeOne[c.ProjectionReport](raw, err)
}

func (t *transaction) CompletedDirectoryImport(school, batch string) (*c.ProjectionReport, error) {
	if err := t.Lock("projection-source:" + school); err != nil {
		return nil, err
	}
	raw, err := t.q.GetCompletedDirectoryImport(t.ctx, db.GetCompletedDirectoryImportParams{
		SchoolID: school,
		Batch:    batch,
	})
	report, err := decodeOne[c.ProjectionReport](raw, err)
	if errors.Is(err, c.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &report, nil
}

func (t *transaction) BeginDirectoryImport(school, batch, attempt string, at time.Time) error {
	if err := t.Lock("projection-source:" + school); err != nil {
		return err
	}
	n, err := t.q.UpsertProjectionImportRunning(t.ctx, db.UpsertProjectionImportRunningParams{
		SchoolID:  school,
		Batch:     batch,
		StartedAt: ts(at),
		Deadline:  ts(at.Add(2 * time.Hour)),
		AttemptID: attempt,
	})
	if err != nil {
		return safe(err)
	}
	if n != 1 {
		return c.ErrConflict
	}
	return nil
}

func (t *transaction) EndDirectoryImport(school, attempt string, success bool, at time.Time) error {
	if err := t.Lock("projection-source:" + school); err != nil {
		return err
	}
	state := "failed"
	if success {
		state = "complete"
	}
	n, err := t.q.UpdateProjectionImportFinished(t.ctx, db.UpdateProjectionImportFinishedParams{
		SchoolID:  school,
		AttemptID: attempt,
		State:     state,
		UpdatedAt: ts(at),
	})
	if err != nil {
		return safe(err)
	}
	if n != 1 {
		return c.ErrConflict
	}
	return nil
}

func (t *transaction) SaveTermOrders(school string, terms []c.TermOrder) error {
	if err := t.touchProjection(school); err != nil {
		return err
	}
	raw, err := encodeJSON(terms)
	if err != nil {
		return err
	}
	valid, err := t.q.CountValidTermOrderObjects(t.ctx, db.CountValidTermOrderObjectsParams{
		Column1:  raw,
		SchoolID: school,
	})
	if err != nil {
		return safe(err)
	}
	if int(valid) != len(terms) {
		return c.ErrInput
	}
	for _, term := range terms {
		encoded, err := encodeJSON(term)
		if err != nil {
			return err
		}
		if err := t.q.UpsertTermOrder(t.ctx, db.UpsertTermOrderParams{
			SchoolID: school,
			ID:       term.ID,
			SortKey:  int32(c.TermOrderKey(term.Year, term.Season)),
			Data:     encoded,
		}); err != nil {
			return safe(err)
		}
	}
	return nil
}

func (t *transaction) projectionVersion(school string) (int64, error) {
	version, err := t.q.GetProjectionHeadVersion(t.ctx, school)
	if err != nil {
		return 0, c.ErrUnavailable
	}
	return version, nil
}

func (t *transaction) projectionManaged(school string) (bool, error) {
	if t.repoDirectoryProjection || c.DirectoryRebuildDeferred(t.ctx) {
		return true, nil
	}
	if school == "" {
		return false, nil
	}
	if yes, ok := t.projectionManagedCache[school]; ok {
		return yes, nil
	}
	exists, err := t.q.HasProjectionHead(t.ctx, school)
	if err != nil {
		return false, safe(err)
	}
	if t.projectionManagedCache == nil {
		t.projectionManagedCache = map[string]bool{}
	}
	t.projectionManagedCache[school] = exists
	return exists, nil
}

func (t *transaction) rebuildActive(school string) error {
	at := time.Now().UTC()
	if !t.mutationTime.IsZero() {
		at = t.mutationTime.UTC()
	}
	_, err := t.RebuildPublishedDirectory(school, at)
	return err
}

func (t *transaction) RebuildPublishedDirectory(school string, at time.Time) (*c.ProjectionReport, error) {
	if c.DirectoryRebuildDeferred(t.ctx) {
		return nil, nil
	}
	exists, err := t.q.HasProjectionHead(t.ctx, school)
	if err != nil {
		return nil, safe(err)
	}
	if !exists {
		return nil, nil
	}
	out, err := t.RebuildDirectory(school, nil, at)
	return &out, err
}

func (t *transaction) flushProjection() error {
	for school := range t.projectionSchools {
		if c.MaintenanceRebuildDeferred(t.ctx) {
			if err := t.markProjectionPending(school); err != nil {
				return err
			}
			continue
		}
		if err := t.rebuildActive(school); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) recordProjectionFailure(school string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reason := "build_failed"
	var df c.DirectoryFailure
	if errors.Is(err, context.DeadlineExceeded) {
		reason = "build_timeout"
	} else if errors.Is(err, context.Canceled) {
		reason = "build_canceled"
	} else if errors.As(err, &df) && df.Reason == "lock_unavailable" {
		reason = "lock_timeout"
	}
	if e := db.New(r.Pool).UpsertProjectionFailure(ctx, db.UpsertProjectionFailureParams{
		SchoolID: school,
		Reason:   reason,
	}); e != nil {
		slog.Error("catalog projection failure could not be persisted", "reason", "database_unavailable")
	}
}

type storedHeadPolicy struct {
	c.DirectoryPolicy
	CutoffExplicit  *bool `json:"_cutoff_explicit,omitempty"`
	EffectiveCutoff int   `json:"_effective_cutoff,omitempty"`
}

func decodeHeadPolicy(raw []byte) (policy c.DirectoryPolicy, cutoffExplicit bool, effectiveCutoff int, err error) {
	var stored storedHeadPolicy
	if err := json.Unmarshal(raw, &stored); err != nil {
		return c.DirectoryPolicy{}, false, 0, err
	}
	explicit := true
	if stored.CutoffExplicit != nil {
		explicit = *stored.CutoffExplicit
	}
	return stored.DirectoryPolicy, explicit, stored.EffectiveCutoff, nil
}

func encodeHeadPolicy(policy c.DirectoryPolicy, cutoffExplicit bool, effectiveCutoff int) ([]byte, error) {
	return json.Marshal(storedHeadPolicy{
		DirectoryPolicy: policy,
		CutoffExplicit:  &cutoffExplicit,
		EffectiveCutoff: effectiveCutoff,
	})
}

func (t *transaction) resolveEffectiveProjectionCutoff(policy c.DirectoryPolicy, cutoffExplicit bool) int {
	displayCutoff := c.TermOrderKey(policy.CutoffYear, policy.CutoffSeason)
	_, _, schoolCutoff, hasSchool := c.FirstTermCutoffFor(t.ctx)
	if !cutoffExplicit && hasSchool {
		return schoolCutoff
	}
	if hasSchool && schoolCutoff > displayCutoff {
		return schoolCutoff
	}
	return displayCutoff
}

func (t *transaction) RebuildDirectory(school string, policy *c.DirectoryPolicy, at time.Time) (out c.ProjectionReport, err error) {
	started := time.Now()
	t.projectionAttempt = school
	if err = t.q.SetProjectionBuildTimeouts(t.ctx); err != nil {
		return out, safe(err)
	}
	if err = t.q.SetLockTimeout10s(t.ctx); err != nil {
		return out, safe(err)
	}
	if err = t.q.SetLocalJitOff(t.ctx); err != nil {
		return out, safe(err)
	}
	if err = t.touchProjection(school); err != nil {
		return
	}
	if err = t.Lock("projection-build"); err != nil {
		return
	}
	exists, err := t.q.HasActiveSchoolObject(t.ctx, school)
	if err != nil {
		return out, safe(err)
	}
	if !exists {
		return out, c.ErrNotFound
	}
	if err = t.ensureMissingTermOrders(school); err != nil {
		return out, err
	}
	out.Policy = c.DefaultDirectoryPolicy()
	cutoffExplicit := policy != nil
	if policy == nil {
		raw, e := t.q.GetProjectionHeadPolicy(t.ctx, school)
		if e == nil {
			var decoded c.DirectoryPolicy
			var wasExplicit bool
			var prevEffective int
			decoded, wasExplicit, prevEffective, e = decodeHeadPolicy(raw)
			if e != nil {
				return out, c.ErrUnavailable
			}
			out.Policy = decoded
			cutoffExplicit = wasExplicit
			year, season, _, hasSchool := c.FirstTermCutoffFor(t.ctx)
			if !cutoffExplicit && hasSchool {
				out.Policy.CutoffYear = year
				out.Policy.CutoffSeason = season
			} else if !hasSchool && prevEffective > 0 {
				t.projectionEffectiveCutoff = max(prevEffective, c.TermOrderKey(out.Policy.CutoffYear, out.Policy.CutoffSeason))
			}
		} else if errors.Is(safe(e), c.ErrNotFound) {
			cutoffExplicit = false
			if year, season, _, explicit := c.FirstTermCutoffFor(t.ctx); explicit {
				out.Policy.CutoffYear = year
				out.Policy.CutoffSeason = season
			}
		} else {
			return out, safe(e)
		}
	} else {
		out.Policy = *policy
	}
	if !out.Policy.Valid() {
		return out, c.ErrInput
	}
	t.projectionCutoffExplicit = cutoffExplicit
	if t.projectionEffectiveCutoff == 0 {
		t.projectionEffectiveCutoff = t.resolveEffectiveProjectionCutoff(out.Policy, cutoffExplicit)
	}
	if err = t.newProjectionGeneration(school, &out, at, nil, 0); err != nil {
		return out, err
	}
	for index := range projectionStepCount {
		if err = t.buildProjectionStep(school, &out, index); err != nil {
			return out, err
		}
	}
	if err = t.prepareProjection(school, &out); err != nil {
		return out, err
	}
	if err = t.pruneProjection(school, out.Version); err != nil {
		return out, err
	}
	out.DurationMS = time.Since(started).Milliseconds()
	if err = t.publishProjection(school, &out, at); err != nil {
		return out, err
	}
	delete(t.projectionSchools, school)
	return out, nil
}

func (t *transaction) ensureMissingTermOrders(school string) error {
	return safe(t.q.InsertMissingTermOrders(t.ctx, school))
}

func (t *transaction) newProjectionGeneration(school string, out *c.ProjectionReport, at time.Time, step *int, base int64) error {
	out.BuiltAt = at
	version, err := t.q.NextProjectionVersion(t.ctx, at.UnixMilli())
	if err != nil {
		return safe(err)
	}
	out.Version = version
	raw, _ := encodeHeadPolicy(out.Policy, t.projectionCutoffExplicit, t.effectiveProjectionCutoff(out.Policy))
	var stepVal *int32
	if step != nil {
		s := int32(*step)
		stepVal = &s
	}
	baseVal := base
	return safe(t.q.InsertProjectionGeneration(t.ctx, db.InsertProjectionGenerationParams{
		Version:       out.Version,
		SchoolID:      school,
		Column3:       raw,
		BuiltAt:       ts(at),
		FormatVersion: projectionFormat,
		BuildStep:     stepVal,
		BuildBase:     &baseVal,
	}))
}

func (t *transaction) effectiveProjectionCutoff(policy c.DirectoryPolicy) int {
	if t.projectionEffectiveCutoff > 0 {
		return t.projectionEffectiveCutoff
	}
	return t.resolveEffectiveProjectionCutoff(policy, true)
}

func (t *transaction) execProjectionBuildStep(index int, school string, version int64, cutoff int32) error {
	switch index {
	case 0:
		return t.q.ProjectionBuildStep01(t.ctx, db.ProjectionBuildStep01Params{Column1: school, Version: version, Column3: cutoff})
	case 1:
		return t.q.ProjectionBuildStep02(t.ctx, db.ProjectionBuildStep02Params{Column1: school, Version: version, Column3: cutoff})
	case 2:
		return t.q.ProjectionBuildStep03(t.ctx, db.ProjectionBuildStep03Params{Column1: school, Version: version, Column3: cutoff})
	case 3:
		return t.q.ProjectionBuildStep04(t.ctx, db.ProjectionBuildStep04Params{Column1: school, Version: version, Column3: cutoff})
	case 4:
		return t.q.ProjectionBuildStep05(t.ctx, db.ProjectionBuildStep05Params{Column1: school, Version: version, Column3: cutoff})
	case 5:
		return t.q.ProjectionBuildStep06(t.ctx, db.ProjectionBuildStep06Params{Column1: school, Version: version, Column3: cutoff})
	case 6:
		return t.q.ProjectionBuildStep07(t.ctx, db.ProjectionBuildStep07Params{Column1: school, Version: version, Column3: cutoff})
	case 7:
		return t.q.ProjectionBuildStep08(t.ctx, db.ProjectionBuildStep08Params{Column1: school, Version: version, Column3: cutoff})
	case 8:
		return t.q.ProjectionBuildStep09(t.ctx, db.ProjectionBuildStep09Params{Column1: school, Version: version, Column3: cutoff})
	case 9:
		return t.q.ProjectionBuildStep10(t.ctx, db.ProjectionBuildStep10Params{Column1: school, Version: version, Column3: cutoff})
	case 10:
		return t.q.ProjectionBuildStep11(t.ctx, db.ProjectionBuildStep11Params{Column1: school, Version: version, Column3: cutoff})
	case 11:
		return t.q.ProjectionBuildStep12(t.ctx, db.ProjectionBuildStep12Params{Column1: school, Version: version, Column3: cutoff})
	case 12:
		return t.q.ProjectionBuildStep13(t.ctx, db.ProjectionBuildStep13Params{Column1: school, Version: version, Column3: cutoff})
	case 13:
		return t.q.ProjectionBuildStep14(t.ctx, db.ProjectionBuildStep14Params{Column1: school, Version: version, Column3: cutoff})
	case 14:
		return t.q.ProjectionBuildStep15(t.ctx, db.ProjectionBuildStep15Params{Column1: school, Version: version, Column3: cutoff})
	case 15:
		return t.q.ProjectionBuildStep16(t.ctx, db.ProjectionBuildStep16Params{Column1: school, Version: version, Column3: cutoff})
	case 16:
		return t.q.ProjectionBuildStep17(t.ctx, db.ProjectionBuildStep17Params{SchoolID: school, Version: version, Column3: cutoff})
	case 17:
		return t.q.ProjectionBuildStep18(t.ctx, db.ProjectionBuildStep18Params{ID: school, Version: version, Column3: cutoff})
	case 18:
		return t.q.ProjectionBuildStep19(t.ctx, db.ProjectionBuildStep19Params{Column1: school, Version: version, Column3: cutoff})
	case 19:
		return t.q.ProjectionBuildStep20(t.ctx, db.ProjectionBuildStep20Params{SchoolID: school, Version: version, Column3: cutoff})
	case 20:
		return t.q.ProjectionBuildStep21(t.ctx, db.ProjectionBuildStep21Params{SchoolID: school, Version: version, Column3: cutoff})
	case 21:
		return t.q.ProjectionBuildStep22(t.ctx, db.ProjectionBuildStep22Params{Column1: school, Version: version, Column3: cutoff})
	default:
		return c.ErrUnavailable
	}
}

func (t *transaction) buildProjectionStep(school string, out *c.ProjectionReport, index int) error {
	stepStarted := time.Now()
	if e := t.execProjectionBuildStep(index, school, out.Version, int32(t.effectiveProjectionCutoff(out.Policy))); e != nil {
		slog.ErrorContext(t.ctx, "catalog projection build failed", "step", index+1, "reason", projectionErrorCode(e))
		return safe(e)
	}
	if index == 0 {
		// Department objects belong to the first build step. Assign their
		// ranks before constructing facets and the cached default pages.
		if err := t.q.RankProjectionDepartments(t.ctx, out.Version); err != nil {
			return safe(err)
		}
	}
	// The child rows inherit the final class mapping. Apply school rules
	// once to classes before materializing their assignments and schedules.
	if index == 5 {
		// Sports and category rules join against the classes just inserted.
		// Analyze them before planning those joins, including on the first build.
		if err := t.q.AnalyzeDirectoryProjection(t.ctx); err != nil {
			return safe(err)
		}
		if e := t.applyDisplayPolicy(school, out); e != nil {
			return e
		}
	}
	if duration := time.Since(stepStarted); duration > 300*time.Millisecond {
		slog.InfoContext(t.ctx, "catalog projection build stage", "step", index+1, "duration_ms", duration.Milliseconds())
	}
	// New generation values have no statistics until this transaction builds
	// them. Refresh after bulk phases to avoid repeated full-scan join plans.
	switch index + 1 {
	case 1, 2, 6, 7, 9, 12, 17:
		if e := t.q.AnalyzeDirectoryProjection(t.ctx); e != nil {
			return safe(e)
		}
	}
	return nil
}

func (t *transaction) prepareProjection(school string, out *c.ProjectionReport) error {
	// Keep category objects and course membership available to detail reads.
	// Only the published filter options are suppressed.
	if len(out.Policy.HiddenCategoryNames) > 0 {
		if err := t.q.DeleteHiddenCategoryProjectionOptions(t.ctx, db.DeleteHiddenCategoryProjectionOptionsParams{
			Version: out.Version,
			Column2: normalizedNames(out.Policy.HiddenCategoryNames),
		}); err != nil {
			return safe(err)
		}
	}
	if err := t.validateProjection(school, out); err != nil {
		return err
	}
	for _, kind := range []string{"course", "teacher"} {
		query, args, e := projectedSelectionQuery(c.DirectoryQuery{Filter: c.Filter{Kind: kind, SchoolID: school}}, out.Version, false)
		if e != nil {
			return e
		}
		var raw []byte
		if e = t.tx.QueryRow(t.ctx, query, args...).Scan(&raw); e != nil {
			return safe(e)
		}
		if e = t.q.InsertProjectionSelection(t.ctx, db.InsertProjectionSelectionParams{
			Version: out.Version,
			Kind:    kind,
			Data:    raw,
		}); e != nil {
			return safe(e)
		}
	}
	selectionsValid, err := t.q.CheckProjectionSelectionsValid(t.ctx, out.Version)
	if err != nil {
		return safe(err)
	}
	if !selectionsValid {
		return c.ErrUnavailable
	}
	if err = t.q.InsertInitialProjectionTombstones(t.ctx, db.InsertInitialProjectionTombstonesParams{
		SchoolID: school,
		Version:  out.Version,
	}); err != nil {
		return safe(err)
	}
	counts, err := t.q.GetProjectionPrepareCounts(t.ctx, out.Version)
	if err != nil {
		return safe(err)
	}
	out.Relations = counts.Relations
	out.TeachingHistory = counts.TeachingHistory
	out.Summaries = counts.Summaries
	out.Documents = counts.Documents
	out.Aliases = counts.Aliases
	out.Selections = counts.Selections
	out.Rows = out.SportsClasses + out.SportsSourceCourses + out.Objects + out.Variants + out.Relations + out.TeachingHistory + out.Options + out.Summaries + out.Documents + out.Aliases + out.Selections
	selectionBytes, err := t.q.GetProjectionSelectionBytes(t.ctx, out.Version)
	if err != nil {
		return safe(err)
	}
	out.Bytes += selectionBytes
	out.StorageBytes, err = t.q.GetProjectionStorageBytes(t.ctx)
	if err != nil {
		return safe(err)
	}
	return nil
}

func (t *transaction) pruneProjection(school string, version int64) error {
	// Keep the candidate and the latest other published generation. Drafts
	// have separate ownership and are invisible to published reads.
	if err := t.q.DeleteOldProjectionGenerations(t.ctx, db.DeleteOldProjectionGenerationsParams{
		SchoolID: school,
		Version:  version,
	}); err != nil {
		return safe(err)
	}
	return safe(t.q.AnalyzeDirectoryProjection(t.ctx))
}

func (t *transaction) publishProjection(school string, out *c.ProjectionReport, at time.Time) error {
	if err := t.publishProjectionChanges(school, out, at); err != nil {
		return err
	}
	return t.publishProjectionHead(school, out)
}

func (t *transaction) publishProjectionChanges(school string, out *c.ProjectionReport, at time.Time) error {
	if err := t.publishProjectionDocuments(school, out.Version, at); err != nil {
		return err
	}
	return t.syncProjectedActivityVisibility(school, out.Version, at)
}

func (t *transaction) publishProjectionHead(school string, out *c.ProjectionReport) error {
	raw, err := encodeHeadPolicy(out.Policy, t.projectionCutoffExplicit, t.effectiveProjectionCutoff(out.Policy))
	if err != nil {
		return c.ErrInput
	}
	if err = t.q.UpsertProjectionHead(t.ctx, db.UpsertProjectionHeadParams{
		SchoolID: school,
		Version:  out.Version,
		Column3:  raw,
	}); err != nil {
		return safe(err)
	}
	if t.projectionManagedCache == nil {
		t.projectionManagedCache = map[string]bool{}
	}
	t.projectionManagedCache[school] = true
	if err = t.q.DeleteProjectionFailure(t.ctx, school); err != nil {
		return safe(err)
	}
	encoded, err := encodeJSON(out)
	if err != nil {
		return err
	}
	return safe(t.q.FinishProjectionGenerationReport(t.ctx, db.FinishProjectionGenerationReportParams{
		Version: out.Version,
		Report:  encoded,
	}))
}

func projectionErrorCode(err error) string {
	// SQLSTATE is safe diagnostic data; query values and database messages are not.
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return "database_unavailable"
}

func (t *transaction) validateProjection(school string, out *c.ProjectionReport) error {
	stats, err := t.q.GetProjectionObjectValidationStats(t.ctx, out.Version)
	if err != nil {
		return safe(err)
	}
	out.Objects = stats.Objects
	out.Courses = stats.Courses
	out.Teachers = stats.Teachers
	out.Marks.Teaching = int(stats.Teaching)
	out.Marks.Official = int(stats.Official)
	out.Marks.Both = int(stats.BothMarks)
	out.Bytes = stats.Bytes
	out.Marks.Eligible = int(out.Teachers)
	if out.Objects > 1000000 || out.Courses > 100000 || out.Teachers > 100000 {
		return c.ErrUnavailable
	}
	extra, err := t.q.GetProjectionExtraBytes(t.ctx, out.Version)
	if err != nil {
		return safe(err)
	}
	out.Bytes += extra
	counts, err := t.q.GetProjectionValidationCounts(t.ctx, db.GetProjectionValidationCountsParams{
		Version:  out.Version,
		SchoolID: school,
	})
	if err != nil {
		return safe(err)
	}
	out.Variants = counts.Variants
	out.Options = counts.Options
	out.InvalidTerms = counts.InvalidTerms
	if out.Variants > 500000 {
		return c.ErrUnavailable
	}
	valid, err := t.q.CheckProjectionInvariants(t.ctx, db.CheckProjectionInvariantsParams{
		Version: out.Version,
		Column2: int32(t.effectiveProjectionCutoff(out.Policy)),
	})
	if err != nil {
		return safe(err)
	}
	if !valid {
		return c.ErrUnavailable
	}
	return nil
}

func (t *transaction) publishProjectionDocuments(school string, version int64, at time.Time) error {
	// Unchanged documents retain their search revision. A search-visible change
	// receives the generation revision and its outbox event atomically.
	if err := t.q.CarryForwardUnchangedProjectionDocuments(t.ctx, db.CarryForwardUnchangedProjectionDocumentsParams{
		SchoolID: school,
		Version:  version,
	}); err != nil {
		return safe(err)
	}
	after := ""
	enqueued := false
	lockedBulk := false
	for {
		rawDocs, err := t.q.ListChangedProjectionDocuments(t.ctx, db.ListChangedProjectionDocumentsParams{
			Version: version,
			ID:      after,
		})
		docs, err := decodeMany[c.DiscoveryDocument](rawDocs, err)
		if err != nil {
			return err
		}
		if len(docs) == 0 {
			break
		}
		if !lockedBulk {
			// Acquire the single exclusive outbox bulk gate once per transaction so
			// concurrent single-aggregate Queue.Enqueue calls cannot commit ahead of
			// this batch, without exhausting max_locks_per_transaction.
			if err := t.q.LockOutboxExclusive(t.ctx); err != nil {
				return safe(err)
			}
			lockedBulk = true
		}
		// Batch insert discovery outbox rows under the already-held school projection
		// lock so large rebuilds do not exhaust PostgreSQL max_locks_per_transaction.
		batch := make([]c.Envelope, 0, len(docs))
		for _, d := range docs {
			id := fmt.Sprintf("projection:%d:%s", version, d.Target.ID)
			env := c.Envelope{
				SpecVersion: "1.0",
				ID:          id,
				Source:      "catalog",
				Type:        "catalog.discovery.v1",
				Subject:     d.Target.ID,
				Time:        at,
				Data: c.ResultData{
					EnglishName: d.EnglishName,
					FormerCodes: d.FormerCodes,
					FormerNames: d.FormerNames,
					TeacherIDs:  d.TeacherIDs,
					Revision:    d.Revision,
					Target:      &d.Target,
					Title:       &d.Title,
					SchoolID:    &d.SchoolID,
					Visible:     &d.Visible,
					Code:        d.Code,
					Aliases:     d.Aliases,
					Ratings:     &d.Ratings,
					At:          &d.At,
				},
			}
			if env.ID == "" || len(env.ID) > 200 || env.Subject == "" || env.Time.IsZero() || env.Data.Revision < 1 {
				return c.ErrInput
			}
			batch = append(batch, env)
		}
		rawBatch, err := encodeJSON(batch)
		if err != nil {
			return err
		}
		if err := t.q.EnqueueOutboxEventsBatch(t.ctx, rawBatch); err != nil {
			return safe(err)
		}
		enqueued = true
		after = docs[len(docs)-1].Target.ID
	}
	if enqueued {
		if err := t.q.NotifyChannelPayload(t.ctx, db.NotifyChannelPayloadParams{
			Column1: "stuhelper_outbox",
			Column2: "catalog",
		}); err != nil {
			return safe(err)
		}
		if err := t.q.NotifyChannel(t.ctx, c.OutboxChannel); err != nil {
			return safe(err)
		}
	}
	return nil
}
