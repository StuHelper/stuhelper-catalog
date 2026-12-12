package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/netip"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

// A fixed database minute is shared by every serving process. Take the global
// counter first so admission and rollback use one lock order across all scopes.
func (r *Repository) TakeTeacherImageSignature(ctx context.Context, user string, ip netip.Addr) error {
	if user == "" || !ip.IsValid() {
		return c.ErrInput
	}
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return safe(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	counters := []struct {
		scope, identity string
		limit           int32
	}{{"global", "", 1200}, {"user", user, 120}, {"ip", ip.Unmap().String(), 240}}
	for _, counter := range counters {
		hash := sha256.Sum256([]byte(counter.identity))
		_, err = q.TakeTeacherImageSignatureCounter(ctx, db.TakeTeacherImageSignatureCounterParams{
			Scope:        counter.scope,
			IdentityHash: hash[:],
			Issued:       counter.limit,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			seconds, err := q.GetTeacherImageSignatureRetryAfter(ctx)
			if err != nil {
				return safe(err)
			}
			return c.TeacherImageRateLimit{RetryAfter: int(seconds)}
		}
		if err != nil {
			return safe(err)
		}
	}
	if err = q.PruneTeacherImageSignatureLimits(ctx, 8); err != nil {
		return safe(err)
	}
	return safe(tx.Commit(ctx))
}
