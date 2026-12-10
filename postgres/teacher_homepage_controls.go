package postgres

import (
	"encoding/json"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) TeacherHomepageControls(school, teacherID string) (c.TeacherHomepageControls, error) {
	row, err := t.q.GetTeacherHomepageControls(t.ctx, db.GetTeacherHomepageControlsParams{
		SchoolID: school,
		ID:       teacherID,
	})
	if err != nil {
		return c.TeacherHomepageControls{}, safe(err)
	}
	out := c.TeacherHomepageControls{
		Revision:       row.Revision,
		PageVisibility: row.PageVisibility,
		Independent:    row.Independent,
	}
	if err := json.Unmarshal(row.Rules, &out.Rules); err != nil {
		return c.TeacherHomepageControls{}, c.ErrUnavailable
	}
	return out, nil
}

func (t *transaction) SaveTeacherHomepageControls(school, teacherID string, in c.TeacherHomepageControls, at time.Time) error {
	if in.Revision < 1 {
		return c.ErrInput
	}
	for _, rule := range in.Rules {
		if rule.Override != nil && rule.Override.Photo != nil && len(rule.Override.Photo.Data) != 0 {
			return c.ErrInput
		}
	}
	rules := in.Rules
	if rules == nil {
		rules = []c.TeacherHomepageFieldRule{}
	}
	raw, err := encodeJSON(rules)
	if err != nil {
		return err
	}
	written, err := t.q.SaveTeacherHomepageControls(t.ctx, db.SaveTeacherHomepageControlsParams{
		SchoolID:       school,
		ID:             teacherID,
		Revision:       in.Revision,
		PageVisibility: in.PageVisibility,
		Column5:        raw,
		UpdatedAt:      ts(at),
	})
	if err = teacherHomepageRowsResult(written, err); err != nil {
		return err
	}
	return t.recheckTeacherImagePublications(school, teacherID)
}

func (t *transaction) TeacherHomepageAllowlist(school string) (c.TeacherHomepageAllowlist, error) {
	row, err := t.q.GetTeacherHomepageAllowlist(t.ctx, school)
	if err != nil {
		return c.TeacherHomepageAllowlist{}, safe(err)
	}
	out := c.TeacherHomepageAllowlist{Revision: row.Revision}
	if err := json.Unmarshal(row.Fields, &out.Fields); err != nil {
		return c.TeacherHomepageAllowlist{}, c.ErrUnavailable
	}
	return out, nil
}

func (t *transaction) SaveTeacherHomepageAllowlist(school string, in c.TeacherHomepageAllowlist, at time.Time) error {
	if in.Revision < 1 {
		return c.ErrInput
	}
	fields := in.Fields
	if fields == nil {
		fields = []c.TeacherHomepageFieldSelector{}
	}
	raw, err := encodeJSON(fields)
	if err != nil {
		return err
	}
	written, err := t.q.SaveTeacherHomepageAllowlist(t.ctx, db.SaveTeacherHomepageAllowlistParams{
		ID:        school,
		Revision:  in.Revision,
		Column3:   raw,
		UpdatedAt: ts(at),
	})
	if err = teacherHomepageRowsResult(written, err); err != nil {
		return err
	}
	return t.recheckTeacherImagePublications(school, "")
}

func (t *transaction) TeacherHomepageOverridePhoto(school, teacherID, photoID string) (c.TeacherHomepageImage, error) {
	return t.overridePhoto(school, teacherID, photoID, true)
}

func (t *transaction) overridePhoto(school, teacherID, photoID string, loadBytes bool) (c.TeacherHomepageImage, error) {
	row, err := t.q.GetTeacherHomepageOverridePhotoMeta(t.ctx, db.GetTeacherHomepageOverridePhotoMetaParams{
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
	return t.readImage(c.TeacherImageKey{Kind: c.OverridePortrait, School: school, OwnerID: teacherID, Digest: out.ID}, out)
}

func (t *transaction) SaveTeacherHomepageOverridePhoto(school, teacherID string, photo c.TeacherHomepageImage) error {
	return t.writeTeacherImage(c.TeacherImageKey{Kind: c.OverridePortrait, School: school, OwnerID: teacherID, Digest: photo.ID}, photo.Bytes, func(inline []byte) error {
		written, err := t.q.SaveTeacherHomepageOverridePhoto(t.ctx, db.SaveTeacherHomepageOverridePhotoParams{
			SchoolID:  school,
			ID:        teacherID,
			PhotoID:   photo.ID,
			MediaType: photo.MediaType,
			Width:     int32(photo.Width),
			Height:    int32(photo.Height),
			Data:      inline,
		})
		return teacherHomepageRowsResult(written, err)
	})
}

func (t *transaction) DeleteTeacherHomepageOverridePhoto(school, teacherID string) error {
	return safe(t.q.DeleteTeacherHomepageOverridePhoto(t.ctx, db.DeleteTeacherHomepageOverridePhotoParams{
		SchoolID:  school,
		TeacherID: teacherID,
	}))
}

func teacherHomepageRowsResult(written int64, err error) error {
	if err != nil {
		return safe(err)
	}
	if written != 1 {
		return c.ErrConflict
	}
	return nil
}
