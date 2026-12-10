package postgres

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (t *transaction) HomepageDetailScope(school string) (c.HomepageDetailScope, error) {
	out := c.HomepageDetailScope{SchoolID: school, Format: "teacher-homepage-scope-v1"}
	revs, err := t.q.GetHomepageDetailScopeRevisions(t.ctx, school)
	if err != nil {
		return out, safe(err)
	}
	out.SourceRevision = revs.SourceRevision
	out.ReviewRevision = revs.ReviewRevision
	rawRows, err := t.q.ListHomepageDetailScopeSites(t.ctx, school)
	rows, err := decodeMany[c.HomepageScopeSite](rawRows, err)
	if err != nil {
		return out, err
	}
	if len(rows) == 0 || len(rows) > 20000 {
		return out, c.ErrConflict
	}
	out.Sites, out.Total = rows, len(rows)
	return out, nil
}

func (t *transaction) ApplyHomepageDetailPatch(in c.HomepageDetailPatch, actor string, at time.Time) error {
	body, err := json.Marshal(in)
	if err != nil {
		return c.ErrInput
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(body))
	row, err := t.q.LockHomepageSiteForPartialPatch(t.ctx, db.LockHomepageSiteForPartialPatchParams{
		SchoolID:   in.SchoolID,
		SiteID:     in.SiteID,
		Url:        in.URL,
		Revision:   in.SourceRevision,
		Revision_2: in.ReviewRevision,
		TeacherID:  in.TeacherID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return c.ErrConflict
	}
	if err != nil {
		return safe(err)
	}
	if row.Revision == in.CheckedAt.UnixMicro() && row.PartialDigest == sum {
		return nil
	}
	if !row.Matched || row.Revision >= in.CheckedAt.UnixMicro() {
		return c.ErrConflict
	}
	var oldProfile c.TeacherHomepage
	if json.Unmarshal(row.Profile, &oldProfile) != nil {
		return c.ErrUnavailable
	}
	if in.PageStatus == "not_found" {
		return t.withdrawPartialHomepage(in, sum, actor, at)
	}
	base := row.PartialBase
	if base == nil {
		// Only the rich full-crawl lists are needed to merge later homepage lists.
		base, err = json.Marshal(c.TeacherHomepage{Fields: oldProfile.Fields, Sections: oldProfile.Sections})
		if err != nil {
			return c.ErrInput
		}
	}
	var original c.TeacherHomepage
	if json.Unmarshal(base, &original) != nil {
		return c.ErrUnavailable
	}
	// Full-crawl text remains the baseline for dynamic lists. A fresh homepage
	// observation replaces its previous contribution to each observed list.
	if _, ok := in.Set["fields"]; ok {
		oldProfile.Fields = original.Fields
	}
	if _, ok := in.Set["sections"]; ok {
		oldProfile.Sections = original.Sections
	}
	updated, err := c.MergeHomepageDetail(oldProfile, in.Set)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(updated)
	if err != nil {
		return c.ErrInput
	}
	observations := map[string]time.Time{}
	for key := range in.Set {
		observations[key] = in.CheckedAt
	}
	if in.Photo != nil {
		observations["photo"] = in.CheckedAt
	}
	dates, err := json.Marshal(observations)
	if err != nil {
		return c.ErrInput
	}
	if err = t.q.UpdateHomepageSitePartialProfile(t.ctx, db.UpdateHomepageSitePartialProfileParams{
		SchoolID:      in.SchoolID,
		SiteID:        in.SiteID,
		Column3:       raw,
		Column4:       base,
		PartialDigest: sum,
		Revision:      in.CheckedAt.UnixMicro(),
		Column7:       dates,
	}); err != nil {
		return safe(err)
	}
	if photo := in.Photo; photo != nil {
		if err := t.q.UpdateHomepageSitePhotoID(t.ctx, db.UpdateHomepageSitePhotoIDParams{
			SchoolID: in.SchoolID,
			SiteID:   in.SiteID,
			PhotoID:  photo.ID,
		}); err != nil {
			return safe(err)
		}
		if err := t.writeHomepagePhoto(in.SchoolID, in.SiteID, *photo); err != nil {
			return err
		}
		if err := t.q.DeleteOtherHomepageSitePhotos(t.ctx, db.DeleteOtherHomepageSitePhotosParams{
			SchoolID: in.SchoolID,
			SiteID:   in.SiteID,
			PhotoID:  photo.ID,
		}); err != nil {
			return safe(err)
		}
	}
	return t.partialHomepageEvent(in, actor, at)
}

func (t *transaction) withdrawPartialHomepage(in c.HomepageDetailPatch, sum, actor string, at time.Time) error {
	if err := t.q.WithdrawHomepageSitePartial(t.ctx, db.WithdrawHomepageSitePartialParams{
		SchoolID:      in.SchoolID,
		SiteID:        in.SiteID,
		PartialDigest: sum,
		Revision:      in.CheckedAt.UnixMicro(),
	}); err != nil {
		return safe(err)
	}
	if err := t.q.DeleteAllHomepageSitePhotos(t.ctx, db.DeleteAllHomepageSitePhotosParams{
		SchoolID: in.SchoolID,
		SiteID:   in.SiteID,
	}); err != nil {
		return safe(err)
	}
	if err := t.q.DeleteAllHomepageSiteBodyRefs(t.ctx, db.DeleteAllHomepageSiteBodyRefsParams{
		SchoolID: in.SchoolID,
		SiteID:   in.SiteID,
	}); err != nil {
		return safe(err)
	}
	changed, err := t.applyHomepageMembership(in.SchoolID, at)
	if err != nil {
		return err
	}
	if err = t.bumpHomepageReview(in.SchoolID); err != nil {
		return err
	}
	if len(changed) > 0 {
		if err = t.syncTeacherDiscoveryAndActivity(in.SchoolID, changed, at); err != nil {
			return err
		}
		if err = t.markHomepageProjectionPending(in.SchoolID, changed); err != nil {
			return err
		}
	}
	return t.partialHomepageEvent(in, actor, at)
}

func (t *transaction) partialHomepageEvent(in c.HomepageDetailPatch, actor string, at time.Time) error {
	return t.Event(c.Event{
		ID:       fmt.Sprintf("teacher-detail:%s:%d", in.SiteID, in.CheckedAt.UnixMicro()),
		Subject:  "school/" + in.SchoolID,
		Type:     "catalog.teacher-homepage.partial.v1",
		SchoolID: in.SchoolID,
		Actor:    actor,
		Time:     at,
		Revision: in.CheckedAt.UnixMicro(),
		Result:   "success",
	})
}
