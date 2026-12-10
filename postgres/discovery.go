package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

var _ c.DiscoverySource = (*Repository)(nil)

// Source history supports unprojected maintenance reads. Only a directory
// publication may enqueue discovery documents for search.
func (t *transaction) saveDiscoveryHistory(o c.Object) error {
	if o.Kind != "school" && o.Kind != "course" && o.Kind != "teacher" {
		return nil
	}
	canonical, e := t.q.CanonicalID(t.ctx, o.ID)
	if e != nil {
		return safe(e)
	}
	d := c.DiscoveryDocument{
		Target:   c.DiscoveryTarget{Source: "catalog", ID: o.ID, Kind: o.Kind},
		Revision: o.Revision,
		Title:    o.Name,
		SchoolID: o.SchoolID,
		Visible:  !o.Inactive && canonical == o.ID,
		At:       o.UpdatedAt,
	}
	if (o.Kind == "school" || o.Kind == "course") && d.Visible {
		d.Code = o.Code
		d.Aliases = append([]string{}, o.Aliases...)
	}
	if o.Kind == "course" && d.Visible {
		d.EnglishName = o.EnglishName
		d.FormerCodes = append([]string{}, o.FormerCodes...)
		d.FormerNames = append([]string{}, o.FormerNames...)
	}
	if !d.Visible {
		d.Title = ""
	}
	raw, err := encodeJSON(d)
	if err != nil {
		return err
	}
	return safe(t.q.InsertDiscoveryHistory(t.ctx, db.InsertDiscoveryHistoryParams{
		ID:       o.ID,
		Revision: o.Revision,
		Data:     raw,
	}))
}

func (t *transaction) DiscoveryCurrent(school string, ids []string) ([]c.DiscoveryDocument, error) {
	if t.projectionRead {
		if _, err := t.projectionVersion(school); err != nil {
			return nil, err
		}
		rows, err := t.q.ListProjectedDiscoveryCurrent(t.ctx, db.ListProjectedDiscoveryCurrentParams{
			SchoolID: school,
			Column2:  ids,
		})
		return decodeMany[c.DiscoveryDocument](rows, err)
	}
	rows, err := t.q.ListSourceDiscoveryCurrent(t.ctx, db.ListSourceDiscoveryCurrentParams{
		Column1:  ids,
		SchoolID: school,
		Column3:  t.requireTeacherDirectory,
	})
	return decodeMany[c.DiscoveryDocument](rows, err)
}

func (t *transaction) syncTeacherDiscoveryAndActivity(school string, ids []string, at time.Time) error {
	if !t.repoTeacherDirectory || school == "" {
		return nil
	}
	projManaged, err := t.projectionManaged(school)
	if err != nil {
		return err
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	type candidate struct {
		obj          c.Object
		canonical    string
		marked       bool
		lastRevision int64
		prev         *c.DiscoveryDocument
	}
	var items []candidate
	addRow := func(rawObj []byte, canonical string, marked bool, lastRev int64, rawPrev []byte) error {
		var item candidate
		item.canonical = canonical
		item.marked = marked
		item.lastRevision = lastRev
		if json.Unmarshal(rawObj, &item.obj) != nil {
			return c.ErrUnavailable
		}
		if len(rawPrev) > 0 {
			var prev c.DiscoveryDocument
			if json.Unmarshal(rawPrev, &prev) != nil {
				return c.ErrUnavailable
			}
			item.prev = &prev
		}
		items = append(items, item)
		return nil
	}
	if ids == nil {
		rows, err := t.q.ListTeacherDiscoverySyncAll(t.ctx, school)
		if err != nil {
			return safe(err)
		}
		items = make([]candidate, 0, len(rows))
		for _, r := range rows {
			if err := addRow(r.ObjectData, r.CanonicalID, r.Marked, r.LastRevision, r.PrevData); err != nil {
				return err
			}
		}
	} else {
		rows, err := t.q.ListTeacherDiscoverySyncByIDs(t.ctx, db.ListTeacherDiscoverySyncByIDsParams{
			SchoolID: school,
			Column2:  ids,
		})
		if err != nil {
			return safe(err)
		}
		items = make([]candidate, 0, len(rows))
		for _, r := range rows {
			if err := addRow(r.ObjectData, r.CanonicalID, r.Marked, r.LastRevision, r.PrevData); err != nil {
				return err
			}
		}
	}

	for _, item := range items {
		o := item.obj
		tsAt := at
		if !o.UpdatedAt.IsZero() && o.UpdatedAt.After(tsAt) {
			tsAt = o.UpdatedAt
		}
		visible := !o.Inactive && item.canonical == o.ID && item.marked
		title := o.Name
		if !visible {
			title = ""
		}
		needEmit := item.prev == nil || o.Revision > item.lastRevision || item.prev.Visible != visible || item.prev.Title != title || item.prev.SchoolID != o.SchoolID
		if !needEmit {
			continue
		}
		rev := o.Revision
		if item.lastRevision+1 > rev {
			rev = item.lastRevision + 1
		}
		d := c.DiscoveryDocument{
			Target:   c.DiscoveryTarget{Source: "catalog", ID: o.ID, Kind: "teacher"},
			Revision: rev,
			Title:    title,
			SchoolID: o.SchoolID,
			Visible:  visible,
			At:       tsAt,
		}
		raw, err := encodeJSON(d)
		if err != nil {
			return err
		}
		if err := t.q.InsertDiscoveryHistory(t.ctx, db.InsertDiscoveryHistoryParams{
			ID:       o.ID,
			Revision: rev,
			Data:     raw,
		}); err != nil {
			return safe(err)
		}
	}
	if projManaged {
		return nil
	}
	return t.syncTeacherActivityVisibility(school, ids, at)
}

type discoveryCursor struct {
	Visibility string
	Epoch      int64
	After      string
	Expires    time.Time
}

// DiscoverySnapshot preserves object versions using transaction visibility on
// immutable history. Retention invalidates existing cursors, never silently resets.
func (r *Repository) DiscoverySnapshot(ctx context.Context, cursor string, limit int) (out c.DiscoveryPage, err error) {
	if r.RequireDirectoryProjection {
		return r.projectedDiscoverySnapshot(ctx, cursor, limit)
	}
	out.Items = []c.DiscoveryDocument{}
	if limit < 1 || limit > 100 || len(cursor) > 16384 {
		return out, c.ErrInput
	}
	state := discoveryCursor{}
	if cursor != "" {
		b, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil || json.Unmarshal(b, &state) != nil || !c.ValidID(state.After) || state.Visibility == "" || !time.Now().Before(state.Expires) {
			return out, c.ErrInput
		}
	}
	tx, e := r.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, safe(e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	epoch, e := q.GetDiscoveryRetentionEpoch(ctx)
	if e != nil {
		return out, safe(e)
	}
	if cursor == "" {
		state.Epoch = epoch
		state.Expires = time.Now().Add(5 * time.Minute)
		state.Visibility, e = q.GetCurrentSnapshot(ctx)
		if e != nil {
			return out, safe(e)
		}
	} else if epoch != state.Epoch {
		return out, c.ErrUnavailable
	}
	if len(state.Visibility) > 8192 || strings.ContainsAny(state.Visibility, "\n\r") {
		return out, c.ErrUnavailable
	}
	rawRows, e := q.ListDiscoverySnapshot(ctx, db.ListDiscoverySnapshotParams{
		Column1: state.Visibility,
		Column2: state.After,
		Limit:   int32(limit + 1),
	})
	rows, e := decodeMany[c.DiscoveryDocument](rawRows, e)
	if e != nil {
		return out, e
	}
	if len(rows) > limit {
		rows = rows[:limit]
		state.After = rows[len(rows)-1].Target.ID
		b, e := json.Marshal(state)
		if e != nil {
			return out, c.ErrUnavailable
		}
		out.Next = base64.RawURLEncoding.EncodeToString(b)
	}
	out.Items = rows
	return out, safe(tx.Commit(ctx))
}
