package postgres

import (
	"context"
	"errors"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

// ReconcileTeacherImages revisits both live publication and storage references.
// Successful items move to the back of the queue. Each item commits separately.
func (r *Repository) ReconcileTeacherImages(ctx context.Context, limit int) (int, error) {
	store, ok := r.TeacherImageStorage.(c.TeacherImageObjects)
	if !ok || limit < 1 || limit > 1000 {
		return 0, c.ErrInput
	}
	if err := db.New(r.Pool).PruneTeacherImageSignatureLimits(ctx, int32(2*limit)); err != nil {
		return 0, safe(err)
	}
	done := 0
	for i := 0; i < limit; i++ {
		links, objects := false, false
		err := r.Transaction(ctx, func(port c.Transaction) error {
			var e error
			links, e = port.(*transaction).checkPublication()
			return e
		})
		if err != nil {
			return done, err
		}
		err = r.Transaction(ctx, func(port c.Transaction) error {
			var e error
			objects, e = port.(*transaction).checkImageObject(store)
			return e
		})
		if err != nil {
			return done, err
		}
		if !links && !objects {
			break
		}
		done++
	}
	return done, nil
}

func (t *transaction) checkPublication() (bool, error) {
	row, err := t.q.GetDueTeacherImagePublication(t.ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, safe(err)
	}
	k := c.TeacherImageKey{
		Kind:    c.TeacherImageKind(row.Kind),
		School:  row.School,
		OwnerID: row.OwnerID,
		Digest:  row.Digest,
	}
	if err := lockImage(t.ctx, t.q, k); err != nil {
		return false, err
	}
	visible, err := t.publicationVisible(k)
	if err != nil {
		return false, err
	}
	class := imageClass(k)
	if visible {
		err = t.q.PostponeTeacherImagePublication(t.ctx, db.PostponeTeacherImagePublicationParams{
			Class:   class,
			Digest:  k.Digest,
			Kind:    string(k.Kind),
			School:  k.School,
			OwnerID: k.OwnerID,
		})
	} else {
		err = t.q.DeleteTeacherImagePublication(t.ctx, db.DeleteTeacherImagePublicationParams{
			Class:   class,
			Digest:  k.Digest,
			Kind:    string(k.Kind),
			School:  k.School,
			OwnerID: k.OwnerID,
		})
		if err == nil {
			err = t.q.ScheduleTeacherImageObjectCheckNow(t.ctx, db.ScheduleTeacherImageObjectCheckNowParams{
				Class:  class,
				Digest: k.Digest,
			})
		}
	}
	return true, safe(err)
}

func (t *transaction) checkImageObject(store c.TeacherImageObjects) (bool, error) {
	due, err := t.q.GetDueTeacherImageObject(t.ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, safe(err)
	}
	class := due.Class
	k := c.TeacherImageKey{Kind: c.SitePortrait, Digest: due.Digest}
	if class == "body" {
		k.Kind = c.BodyImageObject
	}
	if err = lockImage(t.ctx, t.q, k); err != nil {
		return false, err
	}
	state, err := t.q.GetTeacherImageObjectState(t.ctx, db.GetTeacherImageObjectStateParams{
		Class:  class,
		Digest: k.Digest,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, safe(err)
	}
	published, pending, links := state.HasDelivery, state.CopyPending, state.HasLinks
	var retained bool
	if class == "body" {
		retained, err = t.q.IsBodyImageRetainedExternal(t.ctx, k.Digest)
	} else {
		retained, err = t.q.IsAvatarImageRetainedExternal(t.ctx, k.Digest)
	}
	if err != nil {
		return false, safe(err)
	}
	if (!links || !retained) && (published || pending) {
		if err = store.RemoveObject(t.ctx, k, false); err != nil {
			return false, err
		}
		if err = t.q.UpsertTeacherImagePurge(t.ctx, db.UpsertTeacherImagePurgeParams{
			Class:  class,
			Digest: k.Digest,
		}); err != nil {
			return false, safe(err)
		}
		published = false
	}
	if retained {
		err = t.q.UpdateTeacherImageObjectAfterCheck(t.ctx, db.UpdateTeacherImageObjectAfterCheckParams{
			Class:       class,
			Digest:      k.Digest,
			HasDelivery: published,
		})
	} else {
		if err = store.RemoveObject(t.ctx, k, true); err != nil {
			return false, err
		}
		err = t.q.DeleteTeacherImageObject(t.ctx, db.DeleteTeacherImageObjectParams{
			Class:  class,
			Digest: k.Digest,
		})
	}
	return true, safe(err)
}

// TeacherImagePurger reports completion separately from submission so a process
// restart or temporary provider outage can continue polling the original job.
type TeacherImagePurger interface {
	Submit(context.Context, []string) (string, error)
	Status(ctx context.Context, job string, paths []string) (complete, failed bool, err error)
}

// FlushTeacherImagePurges performs one bounded remote call. A transient
// status error leaves the saved job ID intact. Re-invalidating a republished
// object queues a fresh task even if an older task is still processing.
func (r *Repository) FlushTeacherImagePurges(ctx context.Context, limit int, purger TeacherImagePurger) (int, error) {
	if limit < 1 || limit > 100 || purger == nil {
		return 0, c.ErrInput
	}
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, safe(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	job, err := q.GetOldestTeacherImagePurgeJob(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, safe(err)
	}
	names, err := q.ClaimTeacherImagePurgesForJob(ctx, db.ClaimTeacherImagePurgesForJobParams{
		JobID: job,
		Limit: int32(limit),
	})
	if err != nil {
		return 0, safe(err)
	}
	if len(names) == 0 {
		return 0, nil
	}
	var complete, failed bool
	if job == "" {
		job, err = purger.Submit(ctx, names)
		if err == nil && job == "" {
			return 0, c.ErrUnavailable
		}
	} else {
		complete, failed, err = purger.Status(ctx, job, names)
	}
	if err != nil {
		return 0, err
	}
	if complete {
		err = q.DeleteTeacherImagePurgesByPaths(ctx, names)
	} else {
		if failed {
			job = ""
		}
		err = q.UpdateTeacherImagePurgesJobByPaths(ctx, db.UpdateTeacherImagePurgesJobByPathsParams{
			Column1: names,
			JobID:   job,
		})
	}
	if err != nil {
		return 0, safe(err)
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, safe(err)
	}
	if failed {
		return 0, c.ErrUnavailable
	}
	return len(names), nil
}
