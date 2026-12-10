package postgres

import (
	"context"
	"errors"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

func imageClass(k c.TeacherImageKey) string {
	if k.Kind == c.BodyImageObject {
		return "body"
	}
	return "avatars"
}

func lockImage(ctx context.Context, q *db.Queries, k c.TeacherImageKey) error {
	return safe(q.LockImageAdvisory(ctx, imageClass(k)+"/"+k.Digest))
}

// Commit the upload intent on a second connection before any external PUT.
// A failed SQL publication or process crash then remains discoverable without
// granting the runtime permission to enumerate a COS bucket.
func registerImage(ctx context.Context, q *db.Queries, pool *pgxpool.Pool, k c.TeacherImageKey) error {
	if err := lockImage(ctx, q, k); err != nil {
		return err
	}
	register, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := db.New(pool).RegisterTeacherImageObject(register, db.RegisterTeacherImageObjectParams{
		Class:  imageClass(k),
		Digest: k.Digest,
	})
	return safe(err)
}

func (t *transaction) writeTeacherImage(k c.TeacherImageKey, data []byte, publish func([]byte) error) error {
	if _, external := t.teacherImageStorage.(c.TeacherImageObjects); external {
		if err := registerImage(t.ctx, t.q, t.imageRegistryPool, k); err != nil {
			return err
		}
	}
	return t.imageStore().Write(t.ctx, k, data, publish)
}

// PrepareTeacherImage checks publication again under the per-object lock.
// Shared digests get a single edge copy regardless of the number of owners.
func (r *Repository) PrepareTeacherImage(ctx context.Context, k c.TeacherImageKey) error {
	store, ok := r.TeacherImageStorage.(c.TeacherImageObjects)
	if !ok {
		return c.ErrUnavailable
	}
	return r.Transaction(ctx, func(port c.Transaction) error {
		t := port.(*transaction)
		if err := lockImage(ctx, t.q, k); err != nil {
			return err
		}
		visible, err := t.publicationVisible(k)
		if err != nil {
			return err
		}
		if !visible {
			return c.ErrNotFound
		}
		class := imageClass(k)
		exists, err := t.q.GetTeacherImageObjectDelivery(ctx, db.GetTeacherImageObjectDeliveryParams{
			Class:  class,
			Digest: k.Digest,
		})
		if err != nil {
			return safe(err)
		}
		if !exists {
			intent, cancel := context.WithTimeout(ctx, 3*time.Second)
			err = db.New(r.Pool).MarkTeacherImageCopyPending(intent, db.MarkTeacherImageCopyPendingParams{
				Class:  class,
				Digest: k.Digest,
			})
			cancel()
			if err != nil {
				return safe(err)
			}
			if err := store.PublishCopy(ctx, k); err != nil {
				return err
			}
			if err = t.q.MarkTeacherImageDelivered(ctx, db.MarkTeacherImageDeliveredParams{
				Class:  class,
				Digest: k.Digest,
			}); err != nil {
				return safe(err)
			}
		}
		return safe(t.q.InsertTeacherImagePublication(ctx, db.InsertTeacherImagePublicationParams{
			Class:   class,
			Digest:  k.Digest,
			Kind:    string(k.Kind),
			School:  k.School,
			OwnerID: k.OwnerID,
		}))
	})
}

func (t *transaction) publicationVisible(k c.TeacherImageKey) (bool, error) {
	if k.Kind == c.RequestPortrait {
		ok, err := t.q.IsRequestPortraitVisible(t.ctx, db.IsRequestPortraitVisibleParams{
			SchoolID: k.School,
			ID:       k.OwnerID,
			PhotoID:  k.Digest,
		})
		return ok, safe(err)
	}
	teacher, err := t.PublicObject(k.OwnerID)
	if errors.Is(err, c.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if teacher.Kind != "teacher" || teacher.SchoolID != k.School || teacher.Inactive {
		return false, nil
	}
	if k.Kind == c.DirectoryPortrait {
		photos, err := t.directoryPhotos(k.School, []string{k.OwnerID})
		if err != nil || photos[k.OwnerID] == nil {
			return false, err
		}
		visible, err := t.q.IsDirectoryPortraitCached(t.ctx, db.IsDirectoryPortraitCachedParams{
			SourceDigest: photos[k.OwnerID].ID,
			Digest:       k.Digest,
		})
		return visible, safe(err)
	}
	return c.TeacherImageIsPublished(t, teacher, k)
}

func (t *transaction) recheckTeacherImagePublications(school, owner string) error {
	if _, ok := t.teacherImageStorage.(c.TeacherImageObjects); !ok {
		return nil
	}
	return safe(t.q.RecheckTeacherImagePublications(t.ctx, db.RecheckTeacherImagePublicationsParams{
		School:  school,
		Column2: owner,
	}))
}

func (t *transaction) TeacherHomepagePhotoMetadata(school, teacher, digest string, override bool) (c.TeacherHomepageImage, error) {
	if override {
		return t.overridePhoto(school, teacher, digest, false)
	}
	return t.sitePhoto(school, teacher, digest, false)
}
