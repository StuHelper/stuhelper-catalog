package postgres

import (
	"context"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/StuHelper/stuhelper-platform/outbox"
)

func (r *Repository) PruneSentOutbox(ctx context.Context, before time.Time, limit int) (int64, error) {
	if before.IsZero() || limit < 1 || limit > 1000 {
		return 0, c.ErrInput
	}
	n, err := db.New(r.Pool).PruneSentOutbox(ctx, db.PruneSentOutboxParams{
		Column1: ts(before),
		Column2: int32(limit),
	})
	return n, safe(err)
}

func (t *transaction) saveEnvelope(v c.Envelope) error {
	if v.SpecVersion != "1.0" || v.Source != "catalog" || v.ID == "" || len(v.ID) > 200 || v.Subject == "" || v.Type == "" || v.Time.IsZero() || v.Data.Revision < 1 {
		return c.ErrInput
	}
	q := t.repo.outboxQueue()
	if q == nil {
		return c.ErrUnavailable
	}
	raw, err := encodeJSON(v)
	if err != nil {
		return err
	}
	// Coordinate catalog.discovery.v1 single inserts with bulk projection outbox
	// inserts via a single shared gate without blocking unrelated topics or
	// creating share-to-exclusive lock upgrades before flushProjection.
	if v.Type == "catalog.discovery.v1" {
		if err := t.q.LockOutboxShared(t.ctx); err != nil {
			return safe(err)
		}
	}
	if _, err := q.Enqueue(t.ctx, t.tx, outbox.Event{
		Topic:       v.Type,
		AggregateID: v.Subject,
		Revision:    v.Data.Revision,
		Payload:     raw,
	}); err != nil {
		return safe(err)
	}
	return nil
}
