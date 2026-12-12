package postgres

import (
	"bytes"
	"context"
	"errors"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

// Only these Catalog relations participate. Each locked row is its own
// checkpoint. A rollback reads current rows, including post-cutover uploads.
var imageRelationKinds = []c.TeacherImageKind{
	c.SitePortrait,
	c.OverridePortrait,
	c.RequestPortrait,
	c.DirectoryPortrait,
	c.BodyImageObject,
}

func (r *Repository) MigrateTeacherImages(ctx context.Context, store c.TeacherImageStorage, restore bool, limit int) (int, error) {
	if store == nil || limit < 1 || limit > 1000 {
		return 0, c.ErrInput
	}
	count := 0
	for _, kind := range imageRelationKinds {
		for count < limit {
			moved, err := r.migrateTeacherImage(ctx, store, restore, kind)
			if err != nil {
				return count, err
			}
			if !moved {
				break
			}
			count++
		}
	}
	return count, nil
}

func claimNextImageForMigrate(ctx context.Context, q *db.Queries, kind c.TeacherImageKind, restore bool) (tid, digest string, data []byte, err error) {
	switch kind {
	case c.SitePortrait:
		row, e := q.ClaimNextSitePortraitForMigrate(ctx, restore)
		return row.Tid, row.Digest, row.Data, e
	case c.OverridePortrait:
		row, e := q.ClaimNextOverridePortraitForMigrate(ctx, restore)
		return row.Tid, row.Digest, row.Data, e
	case c.RequestPortrait:
		row, e := q.ClaimNextRequestPortraitForMigrate(ctx, restore)
		return row.Tid, row.Digest, row.Data, e
	case c.DirectoryPortrait:
		row, e := q.ClaimNextAvatarCacheForMigrate(ctx, restore)
		return row.Tid, row.Digest, row.Data, e
	case c.BodyImageObject:
		row, e := q.ClaimNextBodyImageForMigrate(ctx, restore)
		return row.Tid, row.Digest, row.Data, e
	default:
		return "", "", nil, c.ErrInput
	}
}

func updateImageDataByTID(ctx context.Context, q *db.Queries, kind c.TeacherImageKind, data []byte, tid string) error {
	switch kind {
	case c.SitePortrait:
		return q.UpdateSitePortraitDataByTID(ctx, db.UpdateSitePortraitDataByTIDParams{Data: data, Column2: tid})
	case c.OverridePortrait:
		return q.UpdateOverridePortraitDataByTID(ctx, db.UpdateOverridePortraitDataByTIDParams{Data: data, Column2: tid})
	case c.RequestPortrait:
		return q.UpdateRequestPortraitDataByTID(ctx, db.UpdateRequestPortraitDataByTIDParams{Data: data, Column2: tid})
	case c.DirectoryPortrait:
		return q.UpdateAvatarCacheDataByTID(ctx, db.UpdateAvatarCacheDataByTIDParams{Data: data, Column2: tid})
	case c.BodyImageObject:
		return q.UpdateBodyImageDataByTID(ctx, db.UpdateBodyImageDataByTIDParams{Data: data, Column2: tid})
	default:
		return c.ErrInput
	}
}

func (r *Repository) migrateTeacherImage(ctx context.Context, store c.TeacherImageStorage, restore bool, kind c.TeacherImageKind) (bool, error) {
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, safe(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	// ctid stays stable while FOR UPDATE holds the row. Re-evaluate the
	// predicate on each transaction instead of persisting physical row IDs.
	tid, digest, data, err := claimNextImageForMigrate(ctx, q, kind, restore)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, safe(err)
	}
	k := c.TeacherImageKey{Kind: kind, Digest: digest}
	if restore {
		data, err = store.Read(ctx, k, nil)
	} else {
		if _, ok := store.(c.TeacherImageObjects); ok {
			if err = registerImage(ctx, q, r.Pool, k); err != nil {
				return false, err
			}
		}
		err = store.Write(ctx, k, data, func(inline []byte) error {
			if inline != nil {
				return c.ErrInput
			}
			copied, e := store.Read(ctx, k, nil)
			if e != nil {
				return e
			}
			if !bytes.Equal(data, copied) {
				return c.ErrUnavailable
			}
			return nil
		})
		data = nil
	}
	if err != nil {
		return false, err
	}
	if err = updateImageDataByTID(ctx, q, kind, data, tid); err != nil {
		return false, safe(err)
	}
	return true, safe(tx.Commit(ctx))
}
