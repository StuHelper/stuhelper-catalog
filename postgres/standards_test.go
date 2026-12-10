package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/StuHelper/stuhelper-platform/outbox"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCatalogLegacyUpgradeAndGooseIdempotency(t *testing.T) {
	legacyRaw, err := os.ReadFile("testdata/legacy_v0140_schema.ddl")
	if err != nil {
		t.Fatal(err)
	}
	repo, owner := activityDatabaseWithInit(t, func(ctx context.Context, db *pgxpool.Pool) error {
		_, err := db.Exec(ctx, string(legacyRaw))
		return err
	})
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := owner.Exec(ctx, `INSERT INTO catalog.outbox(id,data) VALUES
		('projection:10:obj-order', jsonb_build_object('specversion','1.0','id','projection:10:obj-order','source','catalog','type','catalog.discovery.v1','subject','obj-order','time',$1::text,'data',jsonb_build_object('revision',10))),
		('projection:9:obj-order', jsonb_build_object('specversion','1.0','id','projection:9:obj-order','source','catalog','type','catalog.discovery.v1','subject','obj-order','time',$1::text,'data',jsonb_build_object('revision',9))),
		('legacy-sent', jsonb_build_object('specversion','1.0','id','legacy-sent','source','catalog','type','catalog.imported.v1','subject','school/s2','time',$1::text,'data',jsonb_build_object('revision',2)))`,
		now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE catalog.outbox SET sent_at = $1::timestamptz WHERE id = 'legacy-sent'`, now); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, owner); err != nil {
		t.Fatalf("first migrate from legacy schema failed: %v", err)
	}
	if err := Migrate(ctx, owner); err != nil {
		t.Fatalf("idempotent second migrate failed: %v", err)
	}
	var legacyExists bool
	if err := owner.QueryRow(ctx, `SELECT to_regclass('catalog.outbox') IS NOT NULL`).Scan(&legacyExists); err != nil || legacyExists {
		t.Fatalf("legacy catalog.outbox should be dropped after 00002: exists=%v err=%v", legacyExists, err)
	}
	var role string
	if err := repo.Pool.QueryRow(ctx, `SELECT current_user`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `GRANT SELECT,INSERT,UPDATE ON catalog.outbox_events, catalog.inbox_receipts, catalog.inbox_revisions TO `+role); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `GRANT EXECUTE ON FUNCTION catalog.prune_delivered_outbox(timestamptz, integer) TO `+role); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `GRANT USAGE ON ALL SEQUENCES IN SCHEMA catalog TO `+role); err != nil {
		t.Fatal(err)
	}
	// Verify migrated pending events for the same subject relay strictly in revision order (9 before 10).
	var relayedRevs []int64
	q := repo.OutboxQueue()
	for range 4 {
		n, err := q.RelayBatch(ctx, repo.Pool, 10, func(_ context.Context, msg outbox.Event) error {
			relayedRevs = append(relayedRevs, msg.Revision)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	if len(relayedRevs) != 2 || relayedRevs[0] != 9 || relayedRevs[1] != 10 {
		t.Fatalf("migrated outbox events delivered out of revision order: got=%v want=[9 10]", relayedRevs)
	}
	// Verify bounded prune_delivered_outbox works under runtime role without DELETE privilege on outbox_events.
	if n, err := repo.PruneSentOutbox(ctx, now.Add(time.Hour), 10); err != nil || n < 1 {
		t.Fatalf("PruneSentOutbox via SECURITY DEFINER failed: n=%d err=%v", n, err)
	}
	// Verify checksum tamper detection.
	if _, err := owner.Exec(ctx, `UPDATE catalog.schema_migration_checksums SET sha256 = repeat('0', 64) WHERE version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, owner); err == nil {
		t.Fatal("Migrate accepted tampered migration checksum")
	}
}

func TestCatalogOutboxSkipLockedLeaseAndDeadLetter(t *testing.T) {
	repo, _ := activityDatabase(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	q := repo.OutboxQueue()
	if q == nil {
		t.Fatal("OutboxQueue returned nil")
	}
	for i := range 6 {
		id := "lease-event-" + string(rune('a'+i))
		if err := repo.Transaction(ctx, func(raw c.Transaction) error {
			return raw.Event(c.Event{
				ID:       id,
				Subject:  "school/" + id,
				Type:     "catalog.imported.v1",
				SchoolID: "s1",
				Actor:    "issuer:importer",
				Revision: 1,
				Result:   "success",
				Time:     now,
			})
		}); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	delivered := map[string]int{}
	var wg sync.WaitGroup
	for worker := range 2 {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for range 10 {
				n, err := q.RelayBatch(ctx, repo.Pool, 2, func(_ context.Context, msg outbox.Event) error {
					var env c.Envelope
					if err := json.Unmarshal(msg.Payload, &env); err != nil {
						return err
					}
					mu.Lock()
					delivered[env.ID]++
					mu.Unlock()
					return nil
				})
				if err != nil {
					t.Errorf("worker %d relay failed: %v", workerID, err)
					return
				}
				if n == 0 {
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	if len(delivered) != 6 {
		t.Fatalf("expected 6 distinct delivered events, got %d (%v)", len(delivered), delivered)
	}
	for id, count := range delivered {
		if count != 1 {
			t.Fatalf("event %s delivered %d times, want 1", id, count)
		}
	}

	// Verify expired lease takeover, dead-letter transition, RequeueDeadLetter, and RecordInbox.
	if err := repo.Transaction(ctx, func(raw c.Transaction) error {
		return raw.Event(c.Event{
			ID:       "lease-dead-letter",
			Subject:  "school/lease-dead-letter",
			Type:     "catalog.imported.v1",
			SchoolID: "s1",
			Actor:    "issuer:importer",
			Revision: 1,
			Result:   "success",
			Time:     now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Pool.Exec(ctx,
		`UPDATE catalog.outbox_events SET status = 'delivering', lease_owner = 'crashed-worker', lease_until = clock_timestamp() - interval '1 minute', next_attempt_at = clock_timestamp() - interval '1 minute' WHERE aggregate_id = 'school/lease-dead-letter'`,
	); err != nil {
		t.Fatal(err)
	}
	q2, err := outbox.New("catalog")
	if err != nil {
		t.Fatal(err)
	}
	q2.WorkerID = "takeover-worker"
	for range 25 {
		if _, err := repo.Pool.Exec(ctx,
			`UPDATE catalog.outbox_events SET next_attempt_at = clock_timestamp() - interval '1 second', first_failed_at = COALESCE(first_failed_at, clock_timestamp() - interval '25 hours') WHERE aggregate_id = 'school/lease-dead-letter' AND status IN ('pending', 'delivering')`,
		); err != nil {
			t.Fatal(err)
		}
		n, err := q2.RelayBatch(ctx, repo.Pool, 10, func(context.Context, outbox.Event) error {
			return errors.New("downstream_unavailable")
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	deadLetters, err := q2.ListDeadLetters(ctx, repo.Pool, 10)
	if err != nil || len(deadLetters) != 1 || deadLetters[0].AggregateID != "school/lease-dead-letter" {
		t.Fatalf("expected 1 dead letter, got %+v err=%v", deadLetters, err)
	}
	if err := q2.RequeueDeadLetter(ctx, repo.Pool, deadLetters[0].ID); err != nil {
		t.Fatalf("RequeueDeadLetter: %v", err)
	}
	var recovered int
	n, err := q2.RelayBatch(ctx, repo.Pool, 10, func(cbCtx context.Context, ev outbox.Event) error {
		if err := pgx.BeginFunc(cbCtx, repo.Pool, func(tx pgx.Tx) error {
			dup, err := q2.RecordInbox(cbCtx, tx, ev.ID, ev.AggregateID, ev.Revision)
			if err != nil || dup {
				return errors.New("first RecordInbox failed")
			}
			dup2, err := q2.RecordInbox(cbCtx, tx, ev.ID, ev.AggregateID, ev.Revision)
			if err != nil || !dup2 {
				return errors.New("duplicate RecordInbox failed")
			}
			return nil
		}); err != nil {
			return err
		}
		recovered++
		return nil
	})
	if err != nil || n != 1 || recovered != 1 {
		t.Fatalf("requeued dead letter failed: n=%d recovered=%d err=%v", n, recovered, err)
	}

	// Verify exclusive bulk outbox gate prevents a concurrent single saveEnvelope
	// (rev 2) from committing ahead of an uncommitted batch insert (rev 1).
	bulkTx, err := repo.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bulkTx.Rollback(ctx) }()
	bq := db.New(bulkTx)
	if err := bq.LockOutboxExclusive(ctx); err != nil {
		t.Fatal(err)
	}
	rawBatch, _ := encodeJSON([]c.Envelope{{
		SpecVersion: "1.0", ID: "bulk-order:1", Source: "catalog", Type: "catalog.discovery.v1",
		Subject: "same-agg", Time: now, Data: c.ResultData{Revision: 1},
	}})
	if err := bq.EnqueueOutboxEventsBatch(ctx, rawBatch); err != nil {
		t.Fatal(err)
	}
	singleDone := make(chan error, 1)
	go func() {
		singleDone <- repo.Transaction(ctx, func(raw c.Transaction) error {
			return raw.Event(c.Event{
				ID: "single-order:2", Subject: "same-agg", Type: "catalog.discovery.v1",
				SchoolID: "s1", Actor: "issuer:importer", Revision: 2, Result: "success", Time: now,
			})
		})
	}()
	select {
	case err := <-singleDone:
		t.Fatalf("single saveEnvelope committed ahead of uncommitted bulk outbox tx: err=%v", err)
	case <-time.After(120 * time.Millisecond):
	}
	if err := bulkTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-singleDone; err != nil {
		t.Fatalf("single saveEnvelope failed after bulk commit: %v", err)
	}
	var order []int64
	for range 4 {
		n, err := q2.RelayBatch(ctx, repo.Pool, 10, func(_ context.Context, ev outbox.Event) error {
			if ev.AggregateID == "same-agg" {
				order = append(order, ev.Revision)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	if len(order) != 2 || order[0] != 1 || order[1] != 2 {
		t.Fatalf("batch vs single outbox order mismatch: got=%v want=[1 2]", order)
	}
}

func TestCatalogDynamicQuerySQLSafety(t *testing.T) {
	repo, _ := activityDatabase(t)
	ctx := context.Background()
	payload := `' OR 1=1 --; DROP TABLE catalog.objects; --`
	if err := repo.Transaction(ctx, func(raw c.Transaction) error {
		items, err := raw.List(c.Filter{
			Kind:     "course",
			SchoolID: payload,
			Query:    payload,
			Limit:    10,
		})
		if err != nil {
			return err
		}
		if len(items) != 0 {
			t.Fatalf("expected 0 items for injection payload, got %d", len(items))
		}
		return nil
	}); err != nil {
		t.Fatalf("dynamic List query failed on injection payload: %v", err)
	}
	var exists bool
	if err := repo.Pool.QueryRow(ctx, `SELECT to_regclass('catalog.objects') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("catalog.objects table missing after SQL safety check: exists=%v err=%v", exists, err)
	}
}
