package postgres

import (
	"context"
	"encoding/json"
	"errors"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

const teacherHomepageBodyImageBudget int64 = 2 << 30

var _ c.TeacherHomepageBodyMediaTransaction = (*transaction)(nil)

func (t *transaction) TeacherHomepageBodyMedia(school, teacherID string) ([]c.TeacherHomepageBodyMedia, error) {
	raw, e := t.q.GetTeacherHomepageBodyMedia(t.ctx, db.GetTeacherHomepageBodyMediaParams{
		SchoolID: school,
		ID:       teacherID,
	})
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, safe(e)
	}
	var items []c.TeacherHomepageBodyMedia
	if json.Unmarshal(raw, &items) != nil {
		return nil, c.ErrUnavailable
	}
	return items, nil
}

func (t *transaction) TeacherHomepageBodyImage(school, teacherID, imageID string, loadBytes bool) (c.TeacherHomepageImage, error) {
	row, err := t.q.GetTeacherHomepageBodyImageMeta(t.ctx, db.GetTeacherHomepageBodyImageMetaParams{
		SchoolID: school,
		ID:       teacherID,
		ImageID:  imageID,
	})
	if err != nil {
		return c.TeacherHomepageImage{}, safe(err)
	}
	out := c.TeacherHomepageImage{
		ID:        row.ImageID,
		MediaType: row.MediaType,
		Width:     int(row.Width),
		Height:    int(row.Height),
		SizeBytes: int64(row.SizeBytes),
	}
	if !loadBytes {
		return out, nil
	}
	return t.readImage(c.TeacherImageKey{Kind: c.BodyImageObject, Digest: imageID}, out)
}

func (t *transaction) TeacherHomepageBodyImageQuotaExceeded() bool {
	return t.bodyImageQuotaExceeded
}

// Called under the shared image lock, after replacing site rows with the new
// metadata. Keep other schools' references and this school's still-needed
// copies. Reclaim unreferenced bytes before admitting any new copies. Every
// write shares the outer snapshot transaction, including the old refs' removal.
func (t *transaction) replaceTeacherHomepageBodyMedia(in c.TeacherSiteSnapshot, budget int64) error {
	if err := t.q.DeleteStaleTeacherBodyRefs(t.ctx, in.SchoolID); err != nil {
		return safe(err)
	}
	retained, err := t.retainedBodyImageRefs(in.SchoolID)
	if err != nil {
		return err
	}
	pending, err := t.attachStoredBodyImages(in, retained)
	if err != nil {
		return err
	}
	if err := t.storeNewBodyImages(in, pending, retained, budget); err != nil {
		return err
	}
	// Keep ordering and the original page link if the image itself failed
	// validation, was unavailable, or did not fit. Rewrite only affected sites.
	return safe(t.q.StripMissingTeacherBodyImages(t.ctx, in.SchoolID))
}

type bodyImageSource struct {
	site, digest string
}

func (t *transaction) retainedBodyImageRefs(school string) (map[bodyImageSource]bool, error) {
	rows, err := t.q.ListRetainedBodyImageRefs(t.ctx, school)
	if err != nil {
		return nil, safe(err)
	}
	out := make(map[bodyImageSource]bool, len(rows))
	for _, r := range rows {
		out[bodyImageSource{site: r.SiteID, digest: r.ImageID}] = true
	}
	return out, nil
}

type bodyImageReference struct {
	source bodyImageSource
	url    string
	image  c.TeacherHomepageBodyImage
}

type bodyImageCheck struct {
	stored, verified bool
}

// Establish genuine new references to existing blobs before deleting old
// orphans. A current candidate may use the same bytes at a different site,
// but possession of a digest alone is insufficient to give it that reference.
func (t *transaction) attachStoredBodyImages(in c.TeacherSiteSnapshot, retained map[bodyImageSource]bool) ([]bodyImageReference, error) {
	checked := make(map[c.TeacherHomepageBodyImage]bodyImageCheck)
	var pending []bodyImageReference
	for _, site := range in.Sites {
		for _, item := range site.BodyMedia {
			if item.Kind != "image" || item.Image == nil {
				continue
			}
			img := *item.Image
			source := bodyImageSource{site: site.SiteID, digest: img.ID}
			if retained[source] {
				continue
			}
			check, checkedImage := checked[img]
			if !checkedImage {
				var err error
				check, err = t.checkStoredBodyImage(in, img)
				if err != nil {
					return nil, err
				}
				checked[img] = check
			}
			ref := bodyImageReference{source: source, url: site.URL, image: img}
			if !check.stored {
				pending = append(pending, ref)
			} else if check.verified {
				if err := t.insertBodyImageRef(in.SchoolID, ref); err != nil {
					return nil, err
				}
				retained[source] = true
			}
		}
	}
	return pending, nil
}

func (t *transaction) checkStoredBodyImage(in c.TeacherSiteSnapshot, img c.TeacherHomepageBodyImage) (bodyImageCheck, error) {
	var check bodyImageCheck
	stored, err := t.q.HasStoredBodyImage(t.ctx, db.HasStoredBodyImageParams{
		ImageID:   img.ID,
		MediaType: img.MediaType,
		Width:     int32(img.Width),
		Height:    int32(img.Height),
		SizeBytes: int32(img.SizeBytes),
	})
	if err != nil {
		return check, safe(err)
	}
	check.stored = stored
	if check.stored {
		bytes, err := t.readVerifiedBodyImage(in, img)
		check.verified = len(bytes) != 0
		return check, err
	}
	return check, nil
}

func (t *transaction) storeNewBodyImages(in c.TeacherSiteSnapshot, pending []bodyImageReference, retained map[bodyImageSource]bool, budget int64) error {
	if err := t.q.DeleteOrphanBodyImages(t.ctx); err != nil {
		return safe(err)
	}
	used, err := t.q.SumBodyImageBytes(t.ctx)
	if err != nil {
		return safe(err)
	}
	checked := make(map[c.TeacherHomepageBodyImage]bool)
	for _, ref := range pending {
		if retained[ref.source] {
			continue
		}
		img := ref.image
		stored, alreadyChecked := checked[img]
		if !alreadyChecked && !t.bodyImageQuotaExceeded {
			data, err := t.readVerifiedBodyImage(in, img)
			if err != nil {
				return err
			}
			if len(data) != 0 {
				if img.SizeBytes > budget-used {
					t.bodyImageQuotaExceeded = true
				} else if err := t.insertBodyImage(img, data); err != nil {
					return err
				} else {
					stored = true
					used += img.SizeBytes
				}
			}
			checked[img] = stored
		}
		if !stored {
			continue
		}
		if err := t.insertBodyImageRef(in.SchoolID, ref); err != nil {
			return err
		}
		retained[ref.source] = true
	}
	return nil
}

func (t *transaction) readVerifiedBodyImage(in c.TeacherSiteSnapshot, img c.TeacherHomepageBodyImage) ([]byte, error) {
	if in.ReadBodyImage == nil {
		return nil, nil
	}
	data, err := in.ReadBodyImage(t.ctx, img.ID)
	if canceled := t.ctx.Err(); canceled != nil {
		return nil, canceled
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, err
	}
	if err != nil || c.ValidateTeacherHomepageBodyImage(img, data) != nil {
		return nil, nil
	}
	return data, nil
}

func (t *transaction) insertBodyImage(img c.TeacherHomepageBodyImage, data []byte) error {
	return t.writeTeacherImage(c.TeacherImageKey{Kind: c.BodyImageObject, Digest: img.ID}, data, func(inline []byte) error {
		return safe(t.q.InsertBodyImage(t.ctx, db.InsertBodyImageParams{
			ImageID:   img.ID,
			MediaType: img.MediaType,
			Width:     int32(img.Width),
			Height:    int32(img.Height),
			SizeBytes: int32(img.SizeBytes),
			Data:      inline,
		}))
	})
}

func (t *transaction) insertBodyImageRef(school string, ref bodyImageReference) error {
	return safe(t.q.InsertBodyImageRef(t.ctx, db.InsertBodyImageRefParams{
		SchoolID:  school,
		SiteID:    ref.source.site,
		ImageID:   ref.source.digest,
		SourceUrl: ref.url,
	}))
}
