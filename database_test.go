package catalog_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/StuHelper/stuhelper-catalog/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func database(t testing.TB) (*postgres.Repository, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("STUHELPER_CATALOG_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated PostgreSQL test DSN is required")
	}
	ctx := context.Background()
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal("invalid test DSN")
	}
	admin, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	b := make([]byte, 6)
	if _, e = rand.Read(b); e != nil {
		t.Fatal(e)
	}
	name := "academic_catalog_" + hex.EncodeToString(b)
	role := name + "_runtime"
	if _, e = admin.Exec(ctx, `CREATE DATABASE `+name); e != nil {
		t.Fatal(e)
	}
	if _, e = admin.Exec(ctx, `CREATE ROLE `+role+` LOGIN`); e != nil {
		t.Fatal(e)
	}
	dbcfg := cfg.Copy()
	dbcfg.ConnConfig.Database = name
	migration, e := pgxpool.NewWithConfig(ctx, dbcfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		migration.Close()
		if _, e := admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`); e != nil {
			t.Error(e)
		}
		if _, e := admin.Exec(ctx, `DROP ROLE `+role); e != nil {
			t.Error(e)
		}
		admin.Close()
	})
	if e = postgres.Migrate(ctx, migration); e != nil {
		t.Fatal(e)
	}
	if _, e = migration.Exec(ctx, `REVOKE ALL ON SCHEMA public FROM PUBLIC; GRANT CONNECT ON DATABASE `+name+` TO `+role+`; GRANT USAGE ON SCHEMA catalog TO `+role+`; GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA catalog TO `+role+`; REVOKE INSERT,UPDATE,DELETE,TRUNCATE ON catalog.goose_db_version, catalog.schema_migration_checksums FROM `+role+`; REVOKE DELETE,TRUNCATE ON catalog.outbox_events, catalog.inbox_revisions FROM PUBLIC,`+role+`; REVOKE UPDATE,DELETE,TRUNCATE ON catalog.inbox_receipts FROM PUBLIC,`+role+`; REVOKE INSERT,UPDATE,DELETE ON catalog.list_cursor_key FROM `+role+`; CREATE SCHEMA unrelated; CREATE TABLE unrelated.private_data(id integer); REVOKE ALL ON SCHEMA unrelated FROM PUBLIC;`); e != nil {
		t.Fatal(e)
	}
	if _, e = migration.Exec(ctx, `GRANT EXECUTE ON FUNCTION catalog.analyze_directory_projection(), catalog.delete_own_enrollment_replay(text), catalog.prune_delivered_outbox(timestamptz, integer) TO `+role); e != nil {
		t.Fatal(e)
	}
	if _, e = migration.Exec(ctx, `GRANT USAGE ON ALL SEQUENCES IN SCHEMA catalog TO `+role); e != nil {
		t.Fatal(e)
	}
	runtime := dbcfg.Copy()
	runtime.ConnConfig.User = role
	runtime.ConnConfig.Password = ""
	runtime.MaxConns = 12
	pool, e := pgxpool.NewWithConfig(ctx, runtime)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { pool.Close() })
	if _, e = pool.Exec(ctx, `SELECT * FROM unrelated.private_data`); e == nil {
		t.Fatal("runtime identity escaped its schema")
	}
	if _, e = pool.Exec(ctx, `CREATE TABLE catalog.forbidden_ddl(id integer)`); e == nil {
		t.Fatal("runtime identity can execute migrations")
	}
	return &postgres.Repository{Pool: pool}, migration
}

func limitPoolConns(t testing.TB, repo *postgres.Repository, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg := repo.Pool.Config().Copy()
	cfg.MaxConns = maxConns
	limited, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	repo.Pool.Close()
	repo.Pool = limited
	t.Cleanup(func() { limited.Close() })
	return limited
}
