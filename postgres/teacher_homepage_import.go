package postgres

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

type homepageSiteRow struct {
	SiteID       string                       `json:"site_id"`
	Name         string                       `json:"name"`
	Unit         string                       `json:"unit"`
	URL          string                       `json:"url"`
	Reason       string                       `json:"reason"`
	CandidateIDs []string                     `json:"candidate_ids"`
	Count        int64                        `json:"candidate_count"`
	Profile      c.TeacherHomepage            `json:"profile"`
	BodyMedia    []c.TeacherHomepageBodyMedia `json:"body_media"`
	PhotoID      string                       `json:"photo_id"`
	AutoTeacher  string                       `json:"auto_teacher_id"`
	AutoName     string                       `json:"auto_name"`
	AutoDept     string                       `json:"auto_department_id"`
}

func (t *transaction) replaceTeacherHomepageSnapshot(in c.TeacherSiteSnapshot, at time.Time) error {
	if err := t.saveTeacherHomepageSites(in, teacherHomepageBodyImageBudget); err != nil {
		return err
	}
	if err := t.saveTeacherHomepageTeachers(in); err != nil {
		return err
	}
	if err := t.bumpHomepageReview(in.SchoolID); err != nil {
		return err
	}
	if _, err := t.applyHomepageMembership(in.SchoolID, at); err != nil {
		return err
	}
	// Previous Admin clients continue to consume the original automatic
	// classification. The review endpoints show the current human decisions.
	legacy := c.TeacherUnmatchedSnapshot{
		SchoolID: in.SchoolID, Revision: in.Revision, ObservedAt: in.ObservedAt, Items: []c.UnmatchedTeacherSite{},
	}
	for _, site := range in.Sites {
		if !slices.Contains(c.TeacherUnmatchedReasons, site.Reason) {
			continue
		}
		legacy.Items = append(legacy.Items, c.UnmatchedTeacherSite{
			SiteID: site.SiteID, Name: site.Name, Unit: site.Unit, Reason: site.Reason, CandidateCount: site.CandidateCount,
		})
	}
	slices.SortFunc(legacy.Items, func(a, b c.UnmatchedTeacherSite) int {
		return cmp.Compare(a.SiteID, b.SiteID)
	})
	return t.ReplaceTeacherUnmatched(legacy)
}

func (t *transaction) saveTeacherHomepageSites(in c.TeacherSiteSnapshot, bodyImageBudget int64) error {
	if err := t.Lock("teacher-homepage-body-images"); err != nil {
		return err
	}
	if err := t.writeHomepageSiteRows(in); err != nil {
		return err
	}
	if err := t.q.DeleteStaleTeacherHomepageSites(t.ctx, db.DeleteStaleTeacherHomepageSitesParams{
		SchoolID: in.SchoolID,
		Revision: in.Revision,
	}); err != nil {
		return safe(err)
	}
	if err := t.replaceTeacherHomepageBodyMedia(in, bodyImageBudget); err != nil {
		return err
	}
	return t.saveTeacherHomepagePhotos(in)
}

func (t *transaction) writeHomepageSiteRows(in c.TeacherSiteSnapshot) error {
	matches := make(map[string]c.TeacherSiteMatch, len(in.Matches))
	for _, match := range in.Matches {
		matches[match.URL] = match
	}

	// Profiles and photos are transmitted separately. Limit each profile batch
	// by encoded bytes so a sequence of large public profiles cannot fill RAM.
	const maxBatchBytes = 4 << 20
	batch := make([]json.RawMessage, 0, 500)
	batchBytes := 0
	flush := func() error {
		raw, err := json.Marshal(batch)
		if err != nil {
			return c.ErrInput
		}
		if err := t.upsertHomepageSites(in.SchoolID, in.Revision, raw); err != nil {
			return err
		}
		clear(batch)
		batch = batch[:0]
		batchBytes = 0
		return nil
	}
	for _, site := range in.Sites {
		match := matches[site.URL]
		row := homepageSiteRow{
			SiteID: site.SiteID, Name: site.Name, Unit: site.Unit, URL: site.URL, Reason: site.Reason,
			CandidateIDs: site.CandidateTeacherIDs, Count: site.CandidateCount, Profile: site.Profile,
			AutoTeacher: match.TeacherID, AutoName: match.Name, AutoDept: match.DepartmentID,
		}
		row.BodyMedia = site.BodyMedia
		if row.BodyMedia == nil {
			row.BodyMedia = []c.TeacherHomepageBodyMedia{}
		}
		if site.Photo != nil {
			row.PhotoID = site.Photo.ID
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			return c.ErrInput
		}
		if len(batch) == cap(batch) || batchBytes+len(encoded) > maxBatchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		batch = append(batch, encoded)
		batchBytes += len(encoded)
	}
	if len(batch) > 0 {
		if err := flush(); err != nil {
			return err
		}
	}
	return nil
}

func (t *transaction) upsertHomepageSites(school string, revision int64, raw []byte) error {
	return safe(t.q.UpsertHomepageSites(t.ctx, db.UpsertHomepageSitesParams{
		SchoolID: school,
		Revision: revision,
		Column3:  raw,
	}))
}

func (t *transaction) saveTeacherHomepageTeachers(in c.TeacherSiteSnapshot) error {
	if err := t.q.DeleteTeacherHomepageTeachers(t.ctx, in.SchoolID); err != nil {
		return safe(err)
	}
	type row struct {
		TeacherID      string   `json:"teacher_id"`
		Reason         string   `json:"reason"`
		CandidateIDs   []string `json:"candidate_ids"`
		CandidateCount int64    `json:"candidate_count"`
	}
	for page := range slices.Chunk(in.Teachers, 500) {
		batch := make([]row, 0, len(page))
		for _, teacher := range page {
			batch = append(batch, row{teacher.TeacherID, teacher.Reason, teacher.CandidateSiteIDs, teacher.CandidateCount})
		}
		raw, err := json.Marshal(batch)
		if err != nil {
			return c.ErrInput
		}
		inserted, err := t.q.InsertTeacherHomepageTeachers(t.ctx, db.InsertTeacherHomepageTeachersParams{
			SchoolID: in.SchoolID,
			Column2:  raw,
		})
		if err != nil {
			return safe(err)
		}
		if inserted != int64(len(batch)) {
			return c.ErrConflict
		}
	}
	return nil
}

func (t *transaction) saveTeacherHomepagePhotos(in c.TeacherSiteSnapshot) error {
	reusable, err := t.q.ListReusableHomepagePhotos(t.ctx, in.SchoolID)
	if err != nil {
		return safe(err)
	}
	existing := make(map[string]db.ListReusableHomepagePhotosRow, len(reusable))
	for _, photo := range reusable {
		existing[photo.SiteID] = photo
	}
	for _, site := range in.Sites {
		if site.Photo == nil {
			continue
		}
		image := *site.Photo
		stored := existing[site.SiteID]
		if stored.PhotoID == image.ID && stored.MediaType == image.MediaType && int(stored.Width) == image.Width && int(stored.Height) == image.Height {
			continue
		}
		if len(image.Bytes) == 0 {
			if in.ReadPhoto == nil {
				return c.ErrInput
			}
			image.Bytes, err = in.ReadPhoto(t.ctx, image.ID)
			if err != nil {
				if canceled := t.ctx.Err(); canceled != nil {
					return canceled
				}
				return c.ErrInput
			}
		}
		if err := c.ValidateTeacherHomepageImage(image); err != nil {
			return err
		}
		if err := t.writeHomepagePhoto(in.SchoolID, site.SiteID, image); err != nil {
			return err
		}
	}
	return safe(t.q.DeleteStaleHomepagePhotos(t.ctx, in.SchoolID))
}

func (t *transaction) bumpHomepageReview(school string) error {
	return safe(t.q.BumpHomepageReviewState(t.ctx, school))
}

// Manual decisions reserve a site and, for a binding, a catalog teacher. A
// reservation survives a missing website; only a currently usable site may
// supply the official marker. Automatic evidence remains available for revoke.
func (t *transaction) applyHomepageMembership(school string, at time.Time) ([]string, error) {
	changed, err := t.q.ApplyHomepageMembership(t.ctx, db.ApplyHomepageMembershipParams{
		SchoolID:          school,
		OfficialUpdatedAt: ts(at),
	})
	if err != nil {
		return nil, safe(err)
	}
	if changed == nil {
		return []string{}, nil
	}
	return changed, nil
}

func (t *transaction) writeHomepagePhoto(school, siteID string, image c.TeacherHomepageImage) error {
	key := c.TeacherImageKey{Kind: c.SitePortrait, School: school, OwnerID: siteID, Digest: image.ID}
	return t.writeTeacherImage(key, image.Bytes, func(inline []byte) error {
		return safe(t.q.UpsertHomepagePhoto(t.ctx, db.UpsertHomepagePhotoParams{
			SchoolID:  school,
			SiteID:    siteID,
			PhotoID:   image.ID,
			MediaType: image.MediaType,
			Width:     int32(image.Width),
			Height:    int32(image.Height),
			Data:      inline,
		}))
	})
}
