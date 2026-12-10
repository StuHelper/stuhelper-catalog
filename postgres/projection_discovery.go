package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

type projectionDiscoveryCursor struct {
	Versions []int64   `json:"versions"`
	After    string    `json:"after"`
	Expires  time.Time `json:"expires"`
}

// Search consumes this public catalog port. A cursor keeps one complete set of
// immutable generations; pruning invalidates it explicitly instead of mixing data.
func (r *Repository) projectedDiscoverySnapshot(ctx context.Context, cursor string, limit int) (out c.DiscoveryPage, err error) {
	out.Items = []c.DiscoveryDocument{}
	if limit < 1 || limit > 100 || len(cursor) > 16384 {
		return out, c.ErrInput
	}
	state := projectionDiscoveryCursor{Expires: time.Now().Add(5 * time.Minute)}
	if cursor != "" {
		raw, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil || json.Unmarshal(raw, &state) != nil || !c.ValidID(state.After) || len(state.Versions) < 1 || len(state.Versions) > 1000 || !time.Now().Before(state.Expires) {
			return out, c.ErrInput
		}
	}
	tx, e := r.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, safe(e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if cursor == "" {
		versions, e := q.ListProjectionHeadVersions(ctx)
		if e != nil {
			return out, safe(e)
		}
		if len(versions) < 1 || len(versions) > 1000 {
			return out, c.ErrUnavailable
		}
		state.Versions = versions
	} else {
		count, e := q.CountCompleteProjectionGenerations(ctx, state.Versions)
		if e != nil {
			return out, safe(e)
		}
		if int(count) != len(state.Versions) {
			return out, c.ErrUnavailable
		}
	}
	rawRows, e := q.ListProjectionDocumentsPage(ctx, db.ListProjectionDocumentsPageParams{
		Column1: state.Versions,
		Column2: state.After,
		Limit:   int32(limit + 1),
	})
	out.Items, e = decodeMany[c.DiscoveryDocument](rawRows, e)
	if e != nil {
		return out, e
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		state.After = out.Items[len(out.Items)-1].Target.ID
		raw, e := json.Marshal(state)
		if e != nil {
			return out, c.ErrUnavailable
		}
		out.Next = base64.RawURLEncoding.EncodeToString(raw)
	}
	return out, safe(tx.Commit(ctx))
}
