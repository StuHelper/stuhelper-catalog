package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

// InlineTeacherImages keeps publication and the existing bytea write atomic.
type InlineTeacherImages struct{}

func (InlineTeacherImages) Write(_ context.Context, _ c.TeacherImageKey, data []byte, publish func([]byte) error) error {
	return publish(data)
}

func (InlineTeacherImages) Read(_ context.Context, _ c.TeacherImageKey, readInline func() ([]byte, error)) ([]byte, error) {
	return readInline()
}

func (t *transaction) imageStore() c.TeacherImageStorage {
	if t.teacherImageStorage != nil {
		return t.teacherImageStorage
	}
	return InlineTeacherImages{}
}

func (t *transaction) loadImageBytes(k c.TeacherImageKey) ([]byte, error) {
	return t.imageStore().Read(t.ctx, k, func() ([]byte, error) {
		var data []byte
		var err error
		switch k.Kind {
		case c.BodyImageObject:
			data, err = t.q.LoadBodyImageInlineData(t.ctx, k.Digest)
		case c.SitePortrait:
			data, err = t.q.LoadSitePortraitInlineData(t.ctx, db.LoadSitePortraitInlineDataParams{
				SchoolID: k.School,
				SiteID:   k.OwnerID,
				PhotoID:  k.Digest,
			})
		case c.OverridePortrait:
			data, err = t.q.LoadOverridePortraitInlineData(t.ctx, db.LoadOverridePortraitInlineDataParams{
				SchoolID:  k.School,
				TeacherID: k.OwnerID,
				PhotoID:   k.Digest,
			})
		case c.RequestPortrait:
			data, err = t.q.LoadRequestPortraitInlineData(t.ctx, db.LoadRequestPortraitInlineDataParams{
				SchoolID:  k.School,
				RequestID: k.OwnerID,
				PhotoID:   k.Digest,
			})
		default:
			return nil, c.ErrInput
		}
		if err != nil {
			return nil, safe(err)
		}
		if len(data) == 0 {
			return nil, c.ErrUnavailable
		}
		return data, nil
	})
}

func (t *transaction) readImage(k c.TeacherImageKey, image c.TeacherHomepageImage) (c.TeacherHomepageImage, error) {
	data, err := t.loadImageBytes(k)
	if err != nil {
		return c.TeacherHomepageImage{}, err
	}
	limit := 2 << 20
	if k.Kind == c.BodyImageObject {
		limit = c.TeacherHomepageMaxBodyImageBytes
	}
	if len(data) == 0 || len(data) > limit {
		return c.TeacherHomepageImage{}, c.ErrUnavailable
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != k.Digest {
		return c.TeacherHomepageImage{}, c.ErrUnavailable
	}
	image.Bytes = data
	return image, nil
}
