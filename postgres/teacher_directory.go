package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

var _ c.TeacherHomepagePublicationTransaction = (*transaction)(nil)

func (t *transaction) GrantVerifiedTeacherHomepage(school, teacherID string, at time.Time) error {
	if err := t.requireActiveHomepageTeacher(school, teacherID); err != nil {
		return err
	}
	written, err := t.q.GrantVerifiedTeacherHomepage(t.ctx, db.GrantVerifiedTeacherHomepageParams{
		TeacherID:          teacherID,
		SchoolID:           school,
		VerifiedHomepageAt: ts(at),
	})
	if err != nil || written == 0 {
		return safe(err)
	}
	changed := []string{teacherID}
	if err := t.syncTeacherDiscoveryAndActivity(school, changed, at); err != nil {
		return err
	}
	// Publish through the projection worker. A school can continue reviewing
	// requests while an existing generation is being built.
	return t.markHomepageProjectionPending(school, changed)
}

// Import pages update only affected teacher keys once, in the business
// transaction. This avoids both per-assignment round trips and full-table scans
// after each 500-object page. The final full-source refresh also repairs a
// preceding installation that had no markers yet.
func (t *transaction) flushTeachingDirectory() error {
	if len(t.pendingTeachers) == 0 {
		return nil
	}
	ids := make([]string, 0, len(t.pendingTeachers))
	for id := range t.pendingTeachers {
		ids = append(ids, id)
	}
	if err := t.q.FlushTeachingDirectory(t.ctx, db.FlushTeachingDirectoryParams{
		Column1:           ids,
		TeachingUpdatedAt: ts(t.teachingTime),
	}); err != nil {
		return safe(err)
	}
	deferred := c.MaintenanceRebuildDeferred(t.ctx)
	if (t.repoTeacherDirectory || deferred) && len(t.pendingTeacherSchools) > 0 {
		schools := make([]string, 0, len(t.pendingTeacherSchools))
		for school := range t.pendingTeacherSchools {
			schools = append(schools, school)
		}
		slices.Sort(schools)
		for _, school := range schools {
			if t.repoTeacherDirectory {
				if err := t.syncTeacherDiscoveryAndActivity(school, ids, t.teachingTime); err != nil {
					return err
				}
			}
			if deferred {
				if err := t.markDeferredVerifiedHomepageChanges(school, ids); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// An asynchronous directory maintenance write can deactivate or merge an
// approved teacher before the next generation sees that change.
func (t *transaction) markDeferredVerifiedHomepageChanges(school string, ids []string) error {
	changed, err := t.q.ListVerifiedHomepageTeacherIDs(t.ctx, db.ListVerifiedHomepageTeacherIDsParams{
		SchoolID: school,
		Column2:  ids,
	})
	if err != nil {
		return safe(err)
	}
	if len(changed) == 0 {
		return nil
	}
	return t.markHomepageProjectionPending(school, changed)
}

func (t *transaction) TeacherCandidates(school, after string, limit int) ([]c.TeacherCandidate, error) {
	rows, err := t.q.ListTeacherCandidates(t.ctx, db.ListTeacherCandidatesParams{
		SchoolID: school,
		ID:       after,
		Limit:    int32(limit),
	})
	return decodeMany[c.TeacherCandidate](rows, err)
}

func (t *transaction) directoryCounts(school string) (c.TeacherDirectoryResult, error) {
	active, err := t.q.HasProjectionHead(t.ctx, school)
	if err != nil {
		return c.TeacherDirectoryResult{}, safe(err)
	}
	if active {
		return t.projectedMarks(school)
	}
	row, err := t.q.GetUnprojectedDirectoryCounts(t.ctx, school)
	if err != nil {
		return c.TeacherDirectoryResult{}, safe(err)
	}
	return c.TeacherDirectoryResult{
		Teaching: int(row.Teaching),
		Official: int(row.Official),
		Both:     int(row.BothMarks),
		Eligible: int(row.Eligible),
	}, nil
}

func (t *transaction) TeacherHomepageCounts(school string) (c.TeacherHomepageCounts, error) {
	row, err := t.q.GetTeacherHomepageCounts(t.ctx, school)
	if err != nil {
		return c.TeacherHomepageCounts{}, safe(err)
	}
	return c.TeacherHomepageCounts{
		Teaching:         int(row.Teaching),
		Official:         int(row.Official),
		Both:             int(row.BothMarks),
		Eligible:         int(row.Eligible),
		VerifiedHomepage: int(row.VerifiedHomepage),
	}, nil
}

func (t *transaction) RefreshTeachingDirectory(school string, at time.Time) (c.TeacherDirectoryResult, bool, error) {
	if !at.IsZero() && at.After(t.mutationTime) {
		t.mutationTime = at
	}
	if err := t.touchProjection(school); err != nil {
		return c.TeacherDirectoryResult{}, false, err
	}
	changed, err := t.q.RefreshTeachingDirectory(t.ctx, db.RefreshTeachingDirectoryParams{
		SchoolID:          school,
		TeachingUpdatedAt: ts(at),
	})
	if err != nil {
		return c.TeacherDirectoryResult{}, false, safe(err)
	}
	if err := t.syncTeacherDiscoveryAndActivity(school, nil, at); err != nil {
		return c.TeacherDirectoryResult{}, false, err
	}
	counts, err := t.directoryCounts(school)
	return counts, changed > 0, err
}

func (t *transaction) teacherCandidateFingerprint(school string) (string, int, error) {
	rows, err := t.q.ListTeacherCandidateFingerprintRows(t.ctx, school)
	if err != nil {
		return "", 0, safe(err)
	}
	if len(rows) > 100000 {
		return "", 0, c.ErrUnavailable
	}
	candidates := make([]c.TeacherCandidate, 0, len(rows))
	for _, r := range rows {
		candidates = append(candidates, c.TeacherCandidate{
			ID:           r.ID,
			Name:         r.Name,
			DepartmentID: r.DepartmentID,
			Unit:         r.Unit,
		})
	}
	return c.TeacherCandidateFingerprint(candidates), len(candidates), nil
}

func (t *transaction) ReplaceTeacherSites(in c.TeacherSiteSnapshot, actor string, at time.Time) (c.TeacherDirectoryResult, error) {
	digest, err := teacherSiteSnapshotDigest(in)
	if err != nil {
		return c.TeacherDirectoryResult{}, c.ErrInput
	}
	old, err := t.q.GetTeacherSiteSourceState(t.ctx, in.SchoolID)
	if err == nil {
		if in.Revision < old.Revision || in.Revision == old.Revision && digest != old.Digest {
			return c.TeacherDirectoryResult{}, c.ErrConflict
		}
		if in.Revision == old.Revision {
			return t.directoryCounts(in.SchoolID)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return c.TeacherDirectoryResult{}, safe(err)
	}
	newerDetail, err := t.q.HasNewerPartialHomepageSite(t.ctx, db.HasNewerPartialHomepageSiteParams{
		SchoolID: in.SchoolID,
		Revision: in.Revision,
	})
	if err != nil {
		return c.TeacherDirectoryResult{}, safe(err)
	}
	if newerDetail {
		return c.TeacherDirectoryResult{}, c.ErrConflict
	}
	if at.After(t.mutationTime) {
		t.mutationTime = at
	}
	if err := t.touchProjection(in.SchoolID); err != nil {
		return c.TeacherDirectoryResult{}, err
	}
	currentFingerprint, candidateCount, err := t.teacherCandidateFingerprint(in.SchoolID)
	if err != nil {
		return c.TeacherDirectoryResult{}, err
	}
	if currentFingerprint != in.CandidateFingerprint || in.Sites != nil && candidateCount != len(in.Teachers) {
		return c.TeacherDirectoryResult{}, c.ErrConflict
	}
	matches, err := json.Marshal(in.Matches)
	if err != nil {
		return c.TeacherDirectoryResult{}, c.ErrInput
	}
	valid, err := t.q.CountValidTeacherSiteMatches(t.ctx, db.CountValidTeacherSiteMatchesParams{
		Column1:  matches,
		SchoolID: in.SchoolID,
	})
	if err != nil {
		return c.TeacherDirectoryResult{}, safe(err)
	}
	if int(valid) != len(in.Matches) {
		return c.TeacherDirectoryResult{}, c.ErrConflict
	}
	if in.Sites != nil {
		err = t.replaceTeacherHomepageSnapshot(in, at)
	} else {
		err = t.replaceLegacyTeacherSiteMatches(in.SchoolID, matches, at)
	}
	if err != nil {
		return c.TeacherDirectoryResult{}, err
	}
	if err = t.q.UpsertTeacherSiteSource(t.ctx, db.UpsertTeacherSiteSourceParams{
		SchoolID:   in.SchoolID,
		SourceID:   in.SourceID,
		Revision:   in.Revision,
		Digest:     digest,
		ObservedAt: ts(in.ObservedAt),
		UpdatedAt:  ts(at),
	}); err != nil {
		return c.TeacherDirectoryResult{}, safe(err)
	}
	if err := t.Event(c.Event{
		ID:       fmt.Sprintf("teacher-sites:%s:%d", in.SchoolID, in.Revision),
		Subject:  "school/" + in.SchoolID,
		Type:     "catalog.teacher-sites.refreshed.v1",
		SchoolID: in.SchoolID,
		Actor:    actor,
		Revision: in.Revision,
		Result:   "success",
		Time:     at,
	}); err != nil {
		return c.TeacherDirectoryResult{}, err
	}
	if err := t.publishTeacherSiteMarks(in.SchoolID, at); err != nil {
		return c.TeacherDirectoryResult{}, err
	}
	return t.directoryCounts(in.SchoolID)
}

func teacherSiteSnapshotDigest(in c.TeacherSiteSnapshot) (string, error) {
	hash := sha256.New()
	if in.Sites == nil {
		// Preserve the digest of legacy snapshots to support existing replays.
		raw, err := json.Marshal(in)
		if err != nil {
			return "", err
		}
		hash.Write(raw)
	} else {
		sites, teachers := in.Sites, in.Teachers
		in.Sites, in.Teachers = nil, nil
		encoder := json.NewEncoder(hash)
		if err := encoder.Encode(in); err != nil {
			return "", err
		}
		if err := encoder.Encode([2]int{len(sites), len(teachers)}); err != nil {
			return "", err
		}
		for _, site := range sites {
			if err := encoder.Encode(site); err != nil {
				return "", err
			}
		}
		for _, teacher := range teachers {
			if err := encoder.Encode(teacher); err != nil {
				return "", err
			}
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (t *transaction) replaceLegacyTeacherSiteMatches(school string, matches []byte, at time.Time) error {
	v2, err := t.q.HasTeacherHomepageReviewState(t.ctx, school)
	if err != nil {
		return safe(err)
	}
	if v2 {
		return c.ErrConflict
	}
	// Clear the preceding complete set and set this set within the same transaction.
	if err = t.q.ClearLegacyTeacherSiteMatches(t.ctx, db.ClearLegacyTeacherSiteMatchesParams{
		SchoolID:          school,
		OfficialUpdatedAt: ts(at),
	}); err != nil {
		return safe(err)
	}
	return safe(t.q.UpsertLegacyTeacherSiteMatches(t.ctx, db.UpsertLegacyTeacherSiteMatchesParams{
		Column1:           matches,
		SchoolID:          school,
		OfficialUpdatedAt: ts(at),
	}))
}

func (t *transaction) publishTeacherSiteMarks(school string, at time.Time) error {
	if err := t.syncTeacherDiscoveryAndActivity(school, nil, at); err != nil {
		return err
	}
	report, err := t.RebuildPublishedDirectory(school, at)
	if err != nil || report == nil {
		return err
	}
	// This complete generation now reflects every decision under the school
	// lock. Its teacher snapshot replaces the temporary read overlay.
	return safe(t.q.ClearProjectionPendingHomepageArrays(t.ctx, school))
}
