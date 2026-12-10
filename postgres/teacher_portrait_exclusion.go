package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// InstallSitePortraitPolicy applies validated Goose migrations and grants runtime
// access to catalog.teacher_portrait_exclusions without bypassing schema checksums.
func InstallSitePortraitPolicy(ctx context.Context, pool *pgxpool.Pool, runtimeRole string) error {
	if !c.ValidID(runtimeRole) || len(runtimeRole) > 63 {
		return c.ErrInput
	}
	if err := Migrate(ctx, pool); err != nil {
		return err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = db.New(tx).SetLocalLockTimeout3s(ctx); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "GRANT SELECT, INSERT ON catalog.teacher_portrait_exclusions TO "+pgx.Identifier{runtimeRole}.Sanitize()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (t *transaction) ExcludeSitePortrait(school, digest string, sites []string, actor string, at time.Time) error {
	same, err := t.q.CheckPortraitExclusionSame(t.ctx, db.CheckPortraitExclusionSameParams{
		SchoolID: school,
		Digest:   digest,
		Column3:  sites,
	})
	if err == nil {
		if same {
			return nil
		}
		return c.ErrConflict
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return safe(err)
	}
	exact, err := t.q.CheckPortraitExclusionExactSites(t.ctx, db.CheckPortraitExclusionExactSitesParams{
		SchoolID: school,
		PhotoID:  digest,
		Column3:  sites,
	})
	if err != nil {
		return safe(err)
	}
	if !exact {
		return c.ErrConflict
	}
	if err = t.q.InsertPortraitExclusion(t.ctx, db.InsertPortraitExclusionParams{
		SchoolID: school,
		Digest:   digest,
		SiteIds:  sites,
	}); err != nil {
		return safe(err)
	}
	count, err := t.q.ClearExcludedSitePhotosOnSites(t.ctx, db.ClearExcludedSitePhotosOnSitesParams{
		SchoolID: school,
		PhotoID:  digest,
		Column3:  sites,
	})
	if err != nil {
		return safe(err)
	}
	if count != int64(len(sites)) {
		return c.ErrConflict
	}
	count, err = t.q.DeleteExcludedSitePhotos(t.ctx, db.DeleteExcludedSitePhotosParams{
		SchoolID: school,
		PhotoID:  digest,
		Column3:  sites,
	})
	if err != nil {
		return safe(err)
	}
	if count != int64(len(sites)) {
		return c.ErrConflict
	}
	for _, site := range sites {
		if err := t.recordAudit(c.Event{
			ID:       "portrait-exclusion:" + rand.Text(),
			Type:     "catalog.teacher-portrait.excluded.v1",
			Subject:  "teacher-site/" + site,
			SchoolID: school,
			Actor:    actor,
			Time:     at,
			Result:   "success",
		}); err != nil {
			return err
		}
	}
	return nil
}
