package postgres

import (
	"context"
	"errors"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) CachedTeacherAvatar(ctx context.Context, source string, loadBytes bool) (c.TeacherHomepageImage, bool, error) {
	out := c.TeacherHomepageImage{MediaType: "image/jpeg", Width: c.TeacherAvatarSize, Height: c.TeacherAvatarSize}
	row, err := db.New(r.Pool).GetCachedTeacherAvatar(ctx, db.GetCachedTeacherAvatarParams{
		SourceDigest: source,
		Column2:      loadBytes,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, safe(err)
	}
	out.ID = row.Digest
	out.Bytes = row.Data
	if loadBytes && len(out.Bytes) == 0 {
		if r.TeacherImageStorage == nil {
			return out, false, c.ErrUnavailable
		}
		out.Bytes, err = r.TeacherImageStorage.Read(ctx, c.TeacherImageKey{Kind: c.DirectoryPortrait, Digest: out.ID}, func() ([]byte, error) { return nil, c.ErrUnavailable })
	}
	return out, true, err
}

func (r *Repository) CacheTeacherAvatar(ctx context.Context, source string, thumb c.TeacherHomepageImage) error {
	return r.Transaction(ctx, func(port c.Transaction) error {
		t := port.(*transaction)
		// Only cold inserts take this lock. The default READ COMMITTED isolation
		// lets the next writer see the preceding writer's capacity decision.
		if err := t.Lock("teacher-avatar-cache"); err != nil {
			return err
		}
		exists, err := t.q.HasCachedTeacherAvatar(ctx, source)
		if err != nil {
			return safe(err)
		}
		if exists {
			return nil
		}
		if err := t.q.EvictOldestTeacherAvatarIfAtCapacity(ctx, int64(c.TeacherAvatarCacheEntries)); err != nil {
			return safe(err)
		}
		return t.writeTeacherImage(c.TeacherImageKey{Kind: c.DirectoryPortrait, Digest: thumb.ID}, thumb.Bytes, func(inline []byte) error {
			return safe(t.q.InsertCachedTeacherAvatar(ctx, db.InsertCachedTeacherAvatarParams{
				SourceDigest: source,
				Digest:       thumb.ID,
				Data:         inline,
			}))
		})
	})
}
