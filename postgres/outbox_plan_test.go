package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const pendingOutboxPlanSQL = `SELECT payload FROM catalog.outbox_events
WHERE sent_at IS NULL
  AND status IN ('pending', 'delivering')
  AND NOT ((payload->>'subject') = ANY(COALESCE($2::text[], ARRAY[]::text[])))
ORDER BY (payload->>'source') COLLATE "C", (payload->>'subject') COLLATE "C", ((payload->'data'->>'revision')::bigint), (payload->>'id') COLLATE "C"
LIMIT $1`

// Exercise the exact production SQL with the normal planner and a realistic
// sent/pending ratio. Do not disable sequential scans to manufacture an index plan.
func TestPendingOutboxExclusionUsesPartialIndex(t *testing.T) {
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
	t.Cleanup(func() { admin.Close() })
	random := make([]byte, 8)
	if _, e = rand.Read(random); e != nil {
		t.Fatal(e)
	}
	name := "catalog_outbox_plan_" + hex.EncodeToString(random)
	if _, e = admin.Exec(ctx, `CREATE DATABASE `+name); e != nil {
		t.Fatal(e)
	}
	dbcfg := cfg.Copy()
	dbcfg.ConnConfig.Database = name
	pool, e := pgxpool.NewWithConfig(ctx, dbcfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		pool.Close()
		if _, e := admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`); e != nil {
			t.Error(e)
		}
	})
	if e = Migrate(ctx, pool); e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `INSERT INTO catalog.outbox_events(topic,aggregate_id,revision,payload,status,sent_at)
 SELECT 'catalog.discovery.v1',
   CASE WHEN n<=100 THEN 'a-blocked' ELSE 'z-ready' END,
   n,
   jsonb_build_object('id','event-'||n,'source','catalog','subject',CASE WHEN n<=100 THEN 'a-blocked' ELSE 'z-ready' END,'data',jsonb_build_object('revision',n)),
   CASE WHEN n>200 THEN 'delivered' ELSE 'pending' END,
   CASE WHEN n>200 THEN now() ELSE NULL END
 FROM generate_series(1,20200) n;
 ANALYZE catalog.outbox_events`); e != nil {
		t.Fatal(e)
	}
	maximum := make([]string, 1000)
	for i := range maximum {
		maximum[i] = fmt.Sprintf("absent-%d", i)
	}
	maximum[0] = "a-blocked"
	cases := []struct {
		name     string
		excluded []string
		rows     int
	}{{"nil", nil, 100}, {"empty", []string{}, 100}, {"blocked", []string{"a-blocked"}, 100}, {"all", []string{"a-blocked", "z-ready"}, 0}, {"maximum", maximum, 100}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw []byte
			if e := pool.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+pendingOutboxPlanSQL, 100, tc.excluded).Scan(&raw); e != nil {
				t.Fatal(e)
			}
			var plan []struct{ Plan map[string]any }
			if e := json.Unmarshal(raw, &plan); e != nil || len(plan) != 1 {
				t.Fatal(string(raw), e)
			}
			indexed := false
			var walk func(map[string]any)
			walk = func(node map[string]any) {
				if node["Node Type"] == "Seq Scan" {
					t.Fatal("full table scan", string(raw))
				}
				if node["Index Name"] == "catalog_outbox_events_pending" {
					indexed = true
				}
				if children, ok := node["Plans"].([]any); ok {
					for _, child := range children {
						walk(child.(map[string]any))
					}
				}
			}
			walk(plan[0].Plan)
			if !indexed || plan[0].Plan["Actual Rows"] != float64(tc.rows) {
				t.Fatal("unexpected pending query plan", string(raw))
			}
		})
	}
}
