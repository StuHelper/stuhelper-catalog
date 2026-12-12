package catalog_test

import (
	"context"
	"encoding/json"
	"testing"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres"
	"github.com/StuHelper/stuhelper-platform/outbox"
)

func listPendingCatalogOutbox(t *testing.T, repo *postgres.Repository) []c.Envelope {
	t.Helper()
	rows, err := repo.Pool.Query(context.Background(), `
		SELECT payload FROM catalog.outbox_events
		WHERE status = 'pending' AND next_attempt_at <= clock_timestamp()
		ORDER BY created_at, id
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []c.Envelope
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var env c.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		out = append(out, env)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func relayCatalogOutbox(t *testing.T, repo *postgres.Repository, limit int) []c.Envelope {
	t.Helper()
	q := repo.OutboxQueue()
	if q == nil {
		t.Fatal("nil outbox queue")
	}
	var out []c.Envelope
	for len(out) < limit {
		remaining := limit - len(out)
		n, err := q.RelayBatch(context.Background(), repo.Pool, remaining, func(_ context.Context, ev outbox.Event) error {
			var env c.Envelope
			if err := json.Unmarshal(ev.Payload, &env); err != nil {
				return err
			}
			out = append(out, env)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	return out
}
