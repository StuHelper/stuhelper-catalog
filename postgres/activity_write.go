package postgres

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	m "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

// Bucket row locks serialize independent actors. Callers update keys in ID order
// when an operation affects multiple buckets, avoiding inverse lock acquisition.
func (t *transaction) changeActivity(kind, target, school string, day time.Time, firstDelta, secondDelta int64, forcedVisibility *bool, at time.Time) error {
	day = m.ActivityDate(day)
	id := m.ActivityID(kind, target, day)
	if _, _, e := m.ParseActivityID(id); e != nil {
		return e
	}
	date := day.Format(time.DateOnly)
	dDate := pgDate(day)
	row, e := t.q.UpsertActivityBucketDelta(t.ctx, db.UpsertActivityBucketDeltaParams{
		ID:          id,
		Kind:        kind,
		TargetID:    target,
		SchoolID:    school,
		Column5:     dDate,
		FirstCount:  firstDelta,
		SecondCount: secondDelta,
	})
	if e != nil {
		return safe(e)
	}
	first, second, revision := row.FirstCount, row.SecondCount, row.Revision
	if first < 0 {
		return m.ErrUnavailable
	}
	if first > 1000000000 || second < 0 || second > 1000000000 {
		return m.ErrUnavailable
	}
	d := m.Activity{
		Source:   "catalog",
		ID:       id,
		Target:   m.ActivityTarget{Source: "catalog", Kind: kind, ID: target},
		Day:      date,
		Revision: revision,
		Visible:  first > 0 || second > 0,
		Metrics:  map[string]int64{"views": first},
	}
	if forcedVisibility != nil {
		d.Visible = *forcedVisibility && d.Visible
	}
	data, e := json.Marshal(d)
	if e != nil {
		return m.ErrUnavailable
	}
	if e = t.q.UpdateActivityBucketData(t.ctx, db.UpdateActivityBucketDataParams{
		ID:      id,
		Visible: d.Visible,
		Data:    data,
	}); e != nil {
		return safe(e)
	}
	if e = t.q.InsertActivityHistory(t.ctx, db.InsertActivityHistoryParams{
		ID:       id,
		Revision: revision,
		Column3:  dDate,
		Data:     data,
	}); e != nil {
		return safe(e)
	}
	eventID := fmt.Sprintf("activity:%x:%d", sha256.Sum256([]byte(id)), revision)
	visible := d.Visible
	targetDTO := m.DiscoveryTarget{Source: "catalog", Kind: kind, ID: target}
	return t.saveEnvelope(m.Envelope{
		SpecVersion: "1.0",
		ID:          eventID,
		Source:      "catalog",
		Type:        m.ActivityEventType,
		Subject:     id,
		Time:        at,
		Data:        m.ResultData{Source: "catalog", ID: id, Day: d.Day, Revision: revision, Target: &targetDTO, Visible: &visible, Metrics: d.Metrics},
	})
}
