package postgres

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (t *transaction) RestoreTeacherHomepageText(in c.TeacherSiteSnapshot, fileDigest string, checkedAt map[string]time.Time, review []c.LegacyHomepageReview, actor string, at time.Time) error {
	inputDigest, err := teacherSiteSnapshotDigest(in)
	if err != nil {
		return c.ErrInput
	}
	observations, err := json.Marshal(checkedAt)
	if err != nil {
		return c.ErrInput
	}
	held, err := json.Marshal(review)
	if err != nil {
		return c.ErrInput
	}
	state, err := t.q.LockTeacherSiteSourceForRestore(t.ctx, db.LockTeacherSiteSourceForRestoreParams{
		SchoolID:   in.SchoolID,
		SourceID:   in.SourceID,
		Revision:   in.Revision,
		ObservedAt: ts(in.ObservedAt),
		Column5:    fileDigest,
		Column6:    inputDigest,
		Column7:    observations,
		Column8:    held,
	})
	if errors.Is(err, pgx.ErrNoRows) || state.Restored && !state.Identical {
		return c.ErrConflict
	}
	if err != nil || state.Restored {
		return safe(err)
	}
	current, count, err := t.teacherCandidateFingerprint(in.SchoolID)
	if err != nil {
		return err
	}
	if current != in.CandidateFingerprint || count != len(in.Teachers) {
		return c.ErrConflict
	}

	empty, err := t.q.CheckLegacyRestorePreconditions(t.ctx, db.CheckLegacyRestorePreconditionsParams{
		SchoolID:   in.SchoolID,
		Revision:   in.Revision,
		ObservedAt: ts(in.ObservedAt),
	})
	if err != nil {
		return safe(err)
	}
	if !empty {
		return c.ErrConflict
	}

	if err := t.writeHomepageSiteRows(in); err != nil {
		return err
	}
	if err := t.verifyLegacyHomepageMembership(in, held); err != nil {
		return err
	}
	if err := t.saveTeacherHomepageTeachers(in); err != nil {
		return err
	}
	if err := t.bumpHomepageReview(in.SchoolID); err != nil {
		return err
	}
	if err = t.q.SaveLegacyTextRestoreReceipt(t.ctx, db.SaveLegacyTextRestoreReceiptParams{
		SchoolID: in.SchoolID,
		Column2:  fileDigest,
		Column3:  inputDigest,
		Column4:  ts(at),
		Column5:  at.UnixMicro(),
		Column6:  observations,
		Column7:  held,
	}); err != nil {
		return safe(err)
	}
	if _, err := t.applyHomepageMembership(in.SchoolID, at); err != nil {
		return err
	}

	return t.Event(c.Event{
		ID:       fmt.Sprintf("teacher-homepage-restore:%s:%d", in.SchoolID, in.Revision),
		Subject:  "school/" + in.SchoolID,
		Type:     "catalog.teacher-homepage.text-restored.v1",
		SchoolID: in.SchoolID,
		Actor:    actor,
		Result:   "success",
		Time:     at,
		Revision: at.UnixMicro(),
	})
}

// Compare both sets after staging the sites under the school lock. A mismatch
// rolls back every staged row and leaves pending reviews and decisions intact.
func (t *transaction) verifyLegacyHomepageMembership(in c.TeacherSiteSnapshot, held []byte) error {
	matches, err := json.Marshal(in.Matches)
	if err != nil {
		return c.ErrInput
	}
	same, err := t.q.VerifyLegacyHomepageMembership(t.ctx, db.VerifyLegacyHomepageMembershipParams{
		SchoolID: in.SchoolID,
		Column2:  matches,
		Column3:  held,
	})
	if err != nil {
		return safe(err)
	}
	if !same {
		return c.ErrConflict
	}
	return nil
}
