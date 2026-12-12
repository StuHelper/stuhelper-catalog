// Package postgres is the sole owner of catalog SQL and migrations.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	catalog "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/StuHelper/stuhelper-platform/outbox"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	// TeacherImageStorage overrides byte storage; nil uses the existing PostgreSQL rows.
	TeacherImageStorage catalog.TeacherImageStorage
	Pool                *pgxpool.Pool
	// Enable in product composition. Maintenance candidate enumeration has its
	// own authorized port and does not disable this public read filter.
	RequireTeacherDirectory    bool
	RequireDirectoryProjection bool
	directoryOnce              sync.Once
	directoryData              *directoryCache
	outboxOnce                 sync.Once
	outboxQ                    *outbox.Queue
}

func (r *Repository) outboxQueue() *outbox.Queue {
	r.outboxOnce.Do(func() {
		q, err := outbox.New("catalog")
		if err == nil {
			r.outboxQ = q
		}
	})
	return r.outboxQ
}

// OutboxQueue returns the shared platform outbox queue for the catalog schema.
func (r *Repository) OutboxQueue() *outbox.Queue {
	return r.outboxQueue()
}

// FilterOptionsVersion returns a lightweight revision token for the filter-options L3 cache.
func (r *Repository) FilterOptionsVersion(ctx context.Context, _, school string) (string, error) {
	v, err := db.New(r.Pool).GetFilterOptionsVersion(ctx, school)
	if err != nil {
		return "", safe(err)
	}
	return v, nil
}

type transaction struct {
	repo                      *Repository
	imageRegistryPool         *pgxpool.Pool
	teacherImageStorage       catalog.TeacherImageStorage
	projectionRead            bool
	repoDirectoryProjection   bool
	projectionSchools         map[string]bool
	projectionManagedCache    map[string]bool
	projectionAttempt         string
	projectionCutoffExplicit  bool
	projectionEffectiveCutoff int
	directoryData             *directoryCache
	requireTeacherDirectory   bool
	repoTeacherDirectory      bool
	pendingTeachers           map[string]bool
	pendingTeacherSchools     map[string]bool
	teachingTime              time.Time
	mutationTime              time.Time
	bodyImageQuotaExceeded    bool
	tx                        pgx.Tx
	q                         *db.Queries
	ctx                       context.Context
	objects                   map[string]catalog.Record
}

func ts(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func tsPtr(t *time.Time) pgtype.Timestamptz {
	if t == nil || t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func pgDate(t time.Time) pgtype.Date {
	return pgtype.Date{Time: time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), Valid: true}
}

func encodeJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, catalog.ErrInput
	}
	return b, nil
}

func decodeOne[T any](raw []byte, err error) (T, error) {
	var v T
	if err != nil {
		return v, safe(err)
	}
	if json.Unmarshal(raw, &v) != nil {
		return v, catalog.ErrUnavailable
	}
	return v, nil
}

func decodeMany[T any](rows [][]byte, err error) ([]T, error) {
	if err != nil {
		return nil, safe(err)
	}
	out := make([]T, 0, len(rows))
	for _, b := range rows {
		var v T
		if json.Unmarshal(b, &v) != nil {
			return nil, catalog.ErrUnavailable
		}
		out = append(out, v)
	}
	return out, nil
}

func safe(e error) error {
	if e == nil {
		return nil
	}
	if errors.Is(e, pgx.ErrNoRows) {
		return catalog.ErrNotFound
	}
	if errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) {
		return e
	}
	var pg *pgconn.PgError
	if errors.As(e, &pg) {
		switch pg.Code {
		case "23505", "40001", "40P01":
			return catalog.ErrConflict
		case "57014":
			return catalog.DirectoryFailure{Reason: "query_canceled"}
		case "53300":
			return catalog.DirectoryFailure{Reason: "connections_exhausted"}
		case "55P03":
			return catalog.DirectoryFailure{Reason: "lock_unavailable"}
		case "08000", "08003", "08006", "57P01", "57P02", "57P03":
			return catalog.DirectoryFailure{Reason: "database_unavailable"}
		}
	}
	return catalog.ErrUnavailable
}

func (r *Repository) Transaction(ctx context.Context, run func(catalog.Transaction) error) error {
	return r.transaction(ctx, pgx.TxOptions{}, run)
}

func (r *Repository) ReadSnapshot(ctx context.Context, run func(catalog.Transaction) error) error {
	return r.transaction(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, run)
}

func (r *Repository) transaction(ctx context.Context, opts pgx.TxOptions, run func(catalog.Transaction) error) error {
	start := time.Now()
	tx, e := r.Pool.BeginTx(ctx, opts)
	if e != nil || time.Since(start) >= 300*time.Millisecond {
		stats := r.Pool.Stat()
		reason := "slow"
		if errors.Is(e, context.DeadlineExceeded) {
			reason = "deadline_exceeded"
		} else if errors.Is(e, context.Canceled) {
			reason = "canceled"
		} else if e != nil {
			reason = "database_unavailable"
		}
		slog.WarnContext(ctx, "catalog database transaction begin", "reason", reason, "duration_ms", time.Since(start).Milliseconds(), "pool_in_use", stats.AcquiredConns(), "pool_max_open", stats.MaxConns(), "pool_wait_count", stats.EmptyAcquireCount())
	}
	if e != nil {
		return safe(e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	t := &transaction{
		repo:                    r,
		imageRegistryPool:       r.Pool,
		teacherImageStorage:     r.TeacherImageStorage,
		tx:                      tx,
		q:                       db.New(tx),
		ctx:                     ctx,
		objects:                 map[string]catalog.Record{},
		requireTeacherDirectory: r.RequireTeacherDirectory && !catalog.TeacherMaintenanceRead(ctx),
		repoTeacherDirectory:    r.RequireTeacherDirectory,
		directoryData:           r.directoryCache(),
		projectionRead:          r.RequireDirectoryProjection && !catalog.TeacherMaintenanceRead(ctx),
		repoDirectoryProjection: r.RequireDirectoryProjection,
	}
	if e = run(t); e != nil {
		if t.projectionAttempt != "" {
			_ = tx.Rollback(ctx)
			r.recordProjectionFailure(t.projectionAttempt, e)
		}
		return e
	}
	if e = t.flushTeachingDirectory(); e != nil {
		return e
	}
	if e = t.flushProjection(); e != nil {
		_ = tx.Rollback(ctx)
		r.recordProjectionFailure(t.projectionAttempt, e)
		return e
	}
	e = tx.Commit(ctx)
	if e != nil && t.projectionAttempt != "" {
		r.recordProjectionFailure(t.projectionAttempt, e)
	}
	return safe(e)
}

func (t *transaction) Lock(key string) error {
	e := t.q.AdvisoryLock(t.ctx, "catalog:"+key)
	if e == nil {
		clear(t.objects)
	}
	return safe(e)
}

func (t *transaction) Object(id string) (catalog.Record, error) {
	if r, ok := t.objects[id]; ok {
		return r, nil
	}
	raw, err := t.q.GetObject(t.ctx, id)
	r, err := decodeOne[catalog.Record](raw, err)
	if err == nil && len(t.objects) < 10000 {
		if t.objects == nil {
			t.objects = map[string]catalog.Record{}
		}
		t.objects[id] = r
	}
	return r, err
}

func (t *transaction) SaveObject(r catalog.Record) error {
	o := r.Object
	if o.TeacherHomepage != nil || r.Imported.TeacherHomepage != nil {
		return catalog.ErrInput
	}
	if !o.UpdatedAt.IsZero() && o.UpdatedAt.After(t.mutationTime) {
		t.mutationTime = o.UpdatedAt
	}
	if e := t.touchProjection(o.SchoolID); e != nil {
		return e
	}
	if o.Kind == "teacher" || o.Kind == "assignment" {
		if t.pendingTeachers == nil {
			t.pendingTeachers = map[string]bool{}
		}
		if t.pendingTeacherSchools == nil {
			t.pendingTeacherSchools = map[string]bool{}
		}
		t.pendingTeacherSchools[o.SchoolID] = true
		if o.Kind == "teacher" {
			t.pendingTeachers[o.ID] = true
		} else {
			t.pendingTeachers[o.TeacherID] = true
			if old, ok := t.objects[o.ID]; ok && old.Object.TeacherID != "" {
				t.pendingTeachers[old.Object.TeacherID] = true
			}
		}
		if o.UpdatedAt.After(t.teachingTime) {
			t.teachingTime = o.UpdatedAt
		}
	}
	raw, err := encodeJSON(r)
	if err != nil {
		return err
	}
	if e := t.q.InsertHistory(t.ctx, db.InsertHistoryParams{ID: o.ID, Revision: o.Revision, Data: raw}); e != nil {
		return safe(e)
	}
	if e := t.q.UpsertObject(t.ctx, db.UpsertObjectParams{
		ID:           o.ID,
		SchoolID:     o.SchoolID,
		Kind:         o.Kind,
		Name:         o.Name,
		DepartmentID: o.DepartmentID,
		CategoryID:   o.CategoryID,
		NatureID:     o.NatureID,
		CourseID:     o.CourseID,
		TermID:       o.TermID,
		TermCourseID: o.TermCourseID,
		ClassID:      o.ClassID,
		TeacherID:    o.TeacherID,
		Data:         raw,
	}); e != nil {
		return safe(e)
	}
	teacherHistory := t.repoTeacherDirectory && o.Kind == "teacher"
	if !teacherHistory {
		if err := t.saveDiscoveryHistory(o); err != nil {
			return err
		}
	}
	projManaged, e := t.projectionManaged(o.SchoolID)
	if e != nil {
		return e
	}
	if !projManaged && !teacherHistory {
		if err := t.syncActivityVisibility(o); err != nil {
			return err
		}
	}
	if len(t.objects) < 10000 {
		if t.objects == nil {
			t.objects = map[string]catalog.Record{}
		}
		t.objects[o.ID] = r
	} else {
		delete(t.objects, o.ID)
	}
	return nil
}

func (t *transaction) AdvanceSourceRevision(id string, revision int64) error {
	if err := t.q.AdvanceSourceRevision(t.ctx, db.AdvanceSourceRevisionParams{ID: id, Column2: revision}); err != nil {
		return safe(err)
	}
	if record, ok := t.objects[id]; ok {
		record.SourceRevision = revision
		t.objects[id] = record
	}
	return nil
}

func (t *transaction) Enrollment(id string) (catalog.Enrollment, error) {
	raw, err := t.q.GetEnrollment(t.ctx, id)
	return decodeOne[catalog.Enrollment](raw, err)
}

func (t *transaction) ActiveSourceEnrollments(subject, school, source string, limit, through int) ([]catalog.Enrollment, error) {
	rows, err := t.q.ListActiveSourceEnrollments(t.ctx, db.ListActiveSourceEnrollmentsParams{
		Subject:  subject,
		SchoolID: school,
		Column3:  source,
		Limit:    int32(limit),
		Column5:  int32(through),
		Column6:  int32(catalog.FirstTermOrderKeyFor(t.ctx)),
	})
	return decodeMany[catalog.Enrollment](rows, err)
}

func (t *transaction) DeleteOwnerEnrollments(owner string) ([]catalog.OwnedEnrollmentSource, error) {
	rows, err := t.q.DeleteOwnerEnrollments(t.ctx, owner)
	return decodeMany[catalog.OwnedEnrollmentSource](rows, err)
}

func (t *transaction) DeleteEnrollmentReplay(owner, school, source string) error {
	// Preserve the exact JSON encoding used by the existing replay digest.
	material, err := json.Marshal([]string{"own-source", owner, school, source})
	if err != nil {
		return catalog.ErrUnavailable
	}
	return safe(t.q.DeleteOwnEnrollmentReplay(t.ctx, string(material)))
}

func (t *transaction) SaveEnrollment(v catalog.Enrollment) error {
	raw, err := encodeJSON(v)
	if err != nil {
		return err
	}
	return safe(t.q.UpsertEnrollment(t.ctx, db.UpsertEnrollmentParams{
		ID:       v.ID,
		Subject:  v.Subject,
		SchoolID: v.SchoolID,
		CourseID: v.CourseID,
		TermID:   v.TermID,
		Active:   v.Active,
		Data:     raw,
	}))
}

func (t *transaction) Enrollments(subject, school, course, term, after string, limit, through int) ([]catalog.Enrollment, error) {
	return t.enrollments(subject, school, course, term, after, limit, through, false)
}

func (t *transaction) DisplayEnrollments(subject, school, course, term, after string, limit, through int) ([]catalog.Enrollment, error) {
	return t.enrollments(subject, school, course, term, after, limit, through, t.projectionRead)
}

func (t *transaction) enrollments(subject, school, course, term, after string, limit, through int, projectSports bool) ([]catalog.Enrollment, error) {
	if projectSports {
		rows, err := t.q.ListEnrollmentsProjectedSports(t.ctx, db.ListEnrollmentsProjectedSportsParams{
			Subject:  subject,
			SchoolID: school,
			Column3:  course,
			Column4:  term,
			Column5:  after,
			Limit:    int32(limit),
			Column7:  int32(through),
			Column8:  int32(catalog.FirstTermOrderKeyFor(t.ctx)),
		})
		return decodeMany[catalog.Enrollment](rows, err)
	}
	rows, err := t.q.ListEnrollmentsRaw(t.ctx, db.ListEnrollmentsRawParams{
		Subject:  subject,
		SchoolID: school,
		Column3:  course,
		Column4:  term,
		Column5:  after,
		Limit:    int32(limit),
		Column7:  int32(through),
		Column8:  int32(catalog.FirstTermOrderKeyFor(t.ctx)),
	})
	return decodeMany[catalog.Enrollment](rows, err)
}

func (t *transaction) Replay(key string) (catalog.Replay, error) {
	raw, err := t.q.GetReplay(t.ctx, key)
	return decodeOne[catalog.Replay](raw, err)
}

func (t *transaction) SaveReplay(key string, v catalog.Replay) error {
	var expiresAt pgtype.Timestamptz
	if v.Expires && !v.Until.IsZero() {
		expiresAt = ts(v.Until)
	}
	raw, err := encodeJSON(v)
	if err != nil {
		return err
	}
	return safe(t.q.UpsertReplay(t.ctx, db.UpsertReplayParams{
		Key:       key,
		ExpiresAt: expiresAt,
		Data:      raw,
	}))
}

func (r *Repository) PruneReplays(ctx context.Context, before time.Time, limit int) (int64, error) {
	if before.IsZero() || limit < 1 || limit > 1000 {
		return 0, catalog.ErrInput
	}
	n, err := db.New(r.Pool).PruneReplays(ctx, db.PruneReplaysParams{
		ExpiresAt: ts(before),
		Limit:     int32(limit),
	})
	return n, safe(err)
}

func (t *transaction) recordAudit(v catalog.Event) error {
	result := v.Result
	if result == "" {
		result = "unknown"
	}
	reason := ""
	if v.Reason == "catalog.merge" || v.Reason == "catalog.state_change" || catalog.ValidTeacherHomepageAuditReason(v.Type, v.Reason) {
		reason = v.Reason
	}
	actor, target, action, school := v.Actor, v.Subject, v.Type, v.SchoolID
	if v.Type == "catalog.corrected.v1" {
		target = strings.TrimPrefix(target, "object/")
	}
	if actor == "" {
		actor = "unknown"
	}
	if target == "" {
		target = "unknown"
	}
	if action == "" {
		action = "unknown"
	}
	if school == "" {
		school = "*"
	}
	raw, err := encodeJSON(v)
	if err != nil {
		return err
	}
	return safe(t.q.InsertAudit(t.ctx, db.InsertAuditParams{
		ID:          v.ID,
		Reason:      reason,
		Result:      result,
		AuditActor:  actor,
		AuditTarget: target,
		AuditAction: action,
		AuditSchool: school,
		AuditTime:   ts(v.Time),
		Data:        raw,
	}))
}

func (t *transaction) Event(v catalog.Event) error {
	if err := t.recordAudit(v); err != nil {
		return err
	}
	return t.saveEnvelope(catalog.Envelope{
		SpecVersion:     "1.0",
		ID:              v.ID,
		Source:          "catalog",
		Type:            v.Type,
		Subject:         v.Subject,
		Time:            v.Time,
		SchoolID:        v.SchoolID,
		DataContentType: "application/json",
		Data:            catalog.ResultData{Revision: v.Revision},
	})
}

func (t *transaction) HasAssignment(class, teacher string) (bool, error) {
	yes, e := t.q.HasAssignment(t.ctx, db.HasAssignmentParams{Column1: class, Column2: teacher})
	return yes, safe(e)
}
