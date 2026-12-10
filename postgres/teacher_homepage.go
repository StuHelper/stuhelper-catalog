package postgres

import (
	"encoding/json"
	"errors"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (t *transaction) TeacherHomepage(school, teacherID string) (*c.TeacherHomepage, error) {
	row, err := t.q.GetTeacherHomepage(t.ctx, db.GetTeacherHomepageParams{
		SchoolID: school,
		ID:       teacherID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, safe(err)
	}
	var out c.TeacherHomepage
	if json.Unmarshal(row.Profile, &out) != nil {
		return nil, c.ErrUnavailable
	}
	if row.PhotoID != nil {
		out.Photo = &c.TeacherHomepagePhoto{
			ID:          *row.PhotoID,
			ContentType: derefString(row.MediaType),
			Width:       int(derefInt32(row.Width)),
			Height:      int(derefInt32(row.Height)),
		}
	}
	return &out, nil
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefInt32(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

func (t *transaction) TeacherHomepagePhoto(school, teacherID, photoID string) (c.TeacherHomepageImage, error) {
	return t.sitePhoto(school, teacherID, photoID, true)
}

func (t *transaction) sitePhoto(school, teacherID, photoID string, loadBytes bool) (c.TeacherHomepageImage, error) {
	row, err := t.q.GetTeacherSitePhotoMeta(t.ctx, db.GetTeacherSitePhotoMetaParams{
		SchoolID: school,
		ID:       teacherID,
		PhotoID:  photoID,
	})
	if err != nil {
		return c.TeacherHomepageImage{}, safe(err)
	}
	out := c.TeacherHomepageImage{
		ID:        row.PhotoID,
		MediaType: row.MediaType,
		Width:     int(row.Width),
		Height:    int(row.Height),
	}
	if !loadBytes {
		return out, nil
	}
	return t.readImage(c.TeacherImageKey{Kind: c.SitePortrait, School: school, OwnerID: row.SiteID, Digest: out.ID}, out)
}

func (t *transaction) TeacherHomepageSourceRevision(school, teacherID string) (string, int64, error) {
	row, err := t.q.GetTeacherHomepageSourceRevision(t.ctx, db.GetTeacherHomepageSourceRevisionParams{
		SchoolID: school,
		ID:       teacherID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, safe(err)
	}
	return row.SiteID, row.Revision, nil
}

func (t *transaction) SetTeacherSiteDecision(school, siteID string, in c.TeacherSiteDecisionInput, at time.Time) (c.TeacherSiteDecision, error) {
	out := c.TeacherSiteDecision{SiteID: siteID}
	state, err := t.q.GetTeacherSiteDecisionState(t.ctx, db.GetTeacherSiteDecisionStateParams{
		Column1: school,
		Column2: siteID,
	})
	if err != nil {
		return out, safe(err)
	}
	out.DecisionRevision = state.DecisionRevision
	if in.ExpectedRevision == nil || *in.ExpectedRevision != out.DecisionRevision {
		return out, c.ErrConflict
	}
	if in.Action == "revoke" {
		if state.OldAction != "bind" && state.OldAction != "reject" {
			return out, c.ErrConflict
		}
	} else if !state.Listed || in.Action == "bind" && !state.Present {
		return out, c.ErrConflict
	}
	if in.Action == "bind" {
		if err := t.requireActiveHomepageTeacher(school, in.TeacherID); err != nil {
			return out, err
		}
	}
	if in.Action != "revoke" {
		out.Decision = &c.TeacherSiteDecisionValue{Action: in.Action, TeacherID: in.TeacherID}
	}
	if state.OldAction == in.Action && state.OldTeacher == in.TeacherID {
		return out, nil
	}
	out.DecisionRevision++
	if err := t.q.UpsertTeacherSiteDecision(t.ctx, db.UpsertTeacherSiteDecisionParams{
		SchoolID:  school,
		SiteID:    siteID,
		Revision:  out.DecisionRevision,
		Action:    in.Action,
		TeacherID: in.TeacherID,
		Name:      state.Name,
		Unit:      state.Unit,
		UpdatedAt: ts(at),
	}); err != nil {
		return out, safe(err)
	}
	if err := t.bumpHomepageReview(school); err != nil {
		return out, err
	}
	changed, err := t.applyHomepageMembership(school, at)
	if err != nil {
		return out, err
	}
	if len(changed) == 0 {
		return out, nil
	}
	if err := t.syncTeacherDiscoveryAndActivity(school, changed, at); err != nil {
		return out, err
	}
	// A projection build may already be reading a committed set of marks. Its
	// pending watermark must not clear this later decision. The school lock
	// still serializes this decision with catalog and site snapshot writers.
	return out, t.markHomepageProjectionPending(school, changed)
}

func (t *transaction) markHomepageProjectionPending(school string, changed []string) error {
	// Only these teachers can have lost the evidence used by an in-flight
	// generation. A later decision can remove its restored IDs from the set.
	written, err := t.q.MarkHomepageProjectionPending(t.ctx, db.MarkHomepageProjectionPendingParams{
		SchoolID: school,
		Column2:  changed,
	})
	if err != nil || written == 0 {
		return safe(err)
	}
	return safe(t.q.NotifyChannelPayload(t.ctx, db.NotifyChannelPayloadParams{
		Column1: c.ProjectionChannel,
		Column2: school,
	}))
}

func (t *transaction) requireActiveHomepageTeacher(school, teacher string) error {
	exists, err := t.q.IsActiveHomepageTeacher(t.ctx, db.IsActiveHomepageTeacherParams{
		SchoolID: school,
		ID:       teacher,
	})
	if err != nil {
		return safe(err)
	}
	if !exists {
		return c.ErrNotFound
	}
	return nil
}
