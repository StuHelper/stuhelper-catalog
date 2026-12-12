package postgres

import (
	"context"
	"embed"

	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/StuHelper/stuhelper-platform/migrate"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies the embedded Goose SQL migrations for the catalog schema and
// refreshes table statistics and visibility maps after commit.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if err := migrate.Up(ctx, pool, migrate.Options{
		Schema: "catalog",
		FS:     migrationsFS,
		Dir:    "migrations",
	}); err != nil {
		return err
	}
	_, err := pool.Exec(ctx, `VACUUM (ANALYZE) catalog.objects`)
	return err
}

// RollbackActivityCalendar restores UTC buckets while retaining views recorded
// under the Beijing calendar. Quiesce application and relay writes during the
// cutover, and rebuild dependent projections before resuming service.
func RollbackActivityCalendar(ctx context.Context, pool *pgxpool.Pool) error {
	q := db.New(pool)
	exists, err := q.HasUseBeijingActivityDays(ctx)
	if err != nil || !exists {
		return err
	}
	return q.UseBeijingActivityDaysFalse(ctx)
}
