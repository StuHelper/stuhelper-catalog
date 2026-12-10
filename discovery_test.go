package catalog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	c "github.com/StuHelper/stuhelper-catalog"
	a "github.com/StuHelper/stuhelper-catalog/auditquery"
	"github.com/StuHelper/stuhelper-catalog/postgres"
	"slices"
	"strings"
	"testing"
	"time"
)

func publishFixtureDirectory(t *testing.T, s *c.Service, p c.Principal) c.ProjectionReport {
	t.Helper()
	ctx := context.Background()
	if err := s.SaveTermOrders(ctx, p, "school", []c.TermOrder{{ID: "term1", Year: 2023, Season: "autumn"}}); err != nil {
		t.Fatal(err)
	}
	report, err := s.RebuildDirectory(ctx, p, "school", nil)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestProjectedDiscoveryUsesThePublishedTeachingRelations(t *testing.T) {
	s, actor, owner, _ := projectionFixture(t)
	ctx := context.Background()
	repo := s.Repo.(*postgres.Repository)
	in := c.Import{SchoolID: "school", SourceID: "source", Revision: 2, FetchedAt: time.Now(), Objects: []c.Object{
		{ID: "second-teacher", Kind: "teacher", SchoolID: "school", Name: "Second teacher", DepartmentID: "dept"},
		{ID: "second-assignment", Kind: "assignment", SchoolID: "school", Name: "Second assignment", ClassID: "class", TeacherID: "second-teacher"},
		{ID: "second-class", Kind: "class", SchoolID: "school", Name: "Second class", TermCourseID: "spring-offering"},
		{ID: "duplicate-assignment", Kind: "assignment", SchoolID: "school", Name: "Duplicate assignment", ClassID: "second-class", TeacherID: "second-teacher"},
	}}
	if _, err := s.Import(ctx, actor, "second-teacher", in); err != nil {
		t.Fatal(err)
	}
	assertTeachers := func(path string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: want teachers %v, got %v", path, want, got)
		}
	}
	current := func() c.DiscoveryDocument {
		t.Helper()
		results, err := s.DiscoveryCurrent(ctx, actor, []string{"course", "assignment", "class"})
		if err != nil || len(results) != 1 || results[0].Target.ID != "course" {
			t.Fatalf("current discovery must return only the course: %+v %v", results, err)
		}
		return results[0]
	}
	snapshot := func() c.DiscoveryDocument {
		t.Helper()
		p, err := repo.DiscoverySnapshot(ctx, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, doc := range p.Items {
			if doc.Target.ID == "course" {
				return doc
			}
		}
		t.Fatal("published course missing from discovery snapshot")
		return c.DiscoveryDocument{}
	}
	doc := current()
	assertTeachers("current", doc.TeacherIDs, "second-teacher", "teacher")
	assertTeachers("snapshot", snapshot().TeacherIDs, "second-teacher", "teacher")
	var foundEvent bool
	events, err := repo.PendingOutbox(ctx, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type == "catalog.discovery.v1" && event.Subject == "course" && event.Data.Revision == doc.Revision {
			assertTeachers("outbox", event.Data.TeacherIDs, "second-teacher", "teacher")
			foundEvent = true
			break
		}
	}
	if !foundEvent {
		t.Fatal("publishing a change to teachers must generate a new search event")
	}

	// Test upgrading persisted projection data created by an older Catalog.
	before := snapshot().Revision
	if _, err := owner.Exec(ctx, `UPDATE catalog.projection_documents SET data=data-'teacher_ids';
 UPDATE catalog.projection_generations SET format_version=1;
 DROP TABLE catalog.goose_db_version, catalog.schema_migration_checksums`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := postgres.Migrate(ctx, owner); err != nil {
			t.Fatal(err)
		}
		doc := snapshot()
		assertTeachers("migrated snapshot", doc.TeacherIDs, "second-teacher", "teacher")
		if doc.Revision != before {
			t.Fatalf("migration changed the published revision from %d to %d", before, doc.Revision)
		}
	}

	// Current search drops a teacher unavailable during an in-progress rebuild.
	if _, err := owner.Exec(ctx, `INSERT INTO catalog.projection_pending(school_id,requested_at,updated_at,verified_teachers_unavailable_ids)
 VALUES('school',now(),now(),ARRAY['second-teacher'])
 ON CONFLICT(school_id) DO UPDATE SET verified_teachers_unavailable_ids=excluded.verified_teachers_unavailable_ids`); err != nil {
		t.Fatal(err)
	}
	assertTeachers("current with teacher suppressed", current().TeacherIDs, "teacher")
	assertTeachers("unchanged published snapshot", snapshot().TeacherIDs, "second-teacher", "teacher")
}

func TestSourceDiscoveryReadsCorrectionsAfterDirectoryPublication(t *testing.T) {
	s, p, in := fixture(t)
	ctx := context.Background()
	repo := s.Repo.(*postgres.Repository)
	if _, err := s.Import(ctx, p, "seed", in); err != nil {
		t.Fatal(err)
	}
	publishFixtureDirectory(t, s, p)
	name := "Corrected after publication"
	obj, err := s.Correct(ctx, p, "course", "correct", c.Correction{Revision: 1, Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	docs, err := s.DiscoveryCurrent(ctx, c.Principal{Subject: "issuer:student"}, []string{"course"})
	if err != nil || len(docs) != 1 || docs[0].Title != name || docs[0].Revision != obj.Revision {
		t.Fatal(docs, err)
	}
	page, err := repo.DiscoverySnapshot(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range page.Items {
		if doc.Target.ID == "course" && doc.Title == name && doc.Revision == obj.Revision {
			return
		}
	}
	t.Fatal("source snapshot missed the correction")
}

func TestDiscoveryEventsRollbackMergeDeletionAndCurrent(t *testing.T) {
	s, p, in := fixture(t)
	ctx := context.Background()
	repo := s.Repo.(*postgres.Repository)
	in.Objects = append(in.Objects,
		c.Object{ID: "course-other", Kind: "course", SchoolID: "school", Name: "Other"},
		c.Object{ID: "offering-other", Kind: "term_course", SchoolID: "school", Name: "Other offering", CourseID: "course-other", TermID: "term1"},
	)
	if _, e := s.Import(ctx, p, "seed", in); e != nil {
		t.Fatal(e)
	}
	var count int
	if e := repo.Pool.QueryRow(context.Background(), `SELECT count(*) FROM catalog.outbox_events WHERE topic='catalog.discovery.v1'`).Scan(&count); e != nil || count != 0 {
		t.Fatal(count, e)
	}
	first := publishFixtureDirectory(t, s, p)
	repo.RequireDirectoryProjection = true
	if _, e := s.Import(ctx, p, "seed", in); e != nil {
		t.Fatal(e)
	}
	if e := repo.Pool.QueryRow(context.Background(), `SELECT count(*) FROM catalog.outbox_events WHERE topic='catalog.discovery.v1'`).Scan(&count); e != nil || count != 5 {
		t.Fatal(count, e)
	}
	name := "new title"
	obj, e := s.Correct(ctx, p, "course", "correct", c.Correction{Revision: 1, Name: &name})
	if e != nil {
		t.Fatal(e)
	}
	merge := c.MergeInput{TargetID: "course", SourceRevision: 1, TargetRevision: obj.Revision}
	preview, e := s.PreviewMerge(ctx, p, "course-other", merge)
	if e != nil {
		t.Fatal(e)
	}
	merge.PreviewToken = preview.PreviewToken
	_, e = s.Merge(ctx, p, "course-other", "merge", merge)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Delete(ctx, p, "teacher", "delete", c.ObjectState{Revision: 1}); e != nil {
		t.Fatal(e)
	}
	current, e := s.DiscoveryCurrent(ctx, c.Principal{Subject: "issuer:student"}, []string{"course", "course-other", "teacher", "teacher2", "missing"})
	if e != nil || len(current) != 2 || current[0].Target.ID != "course" || current[0].Revision <= first.Version {
		t.Fatal(current, e)
	}
	s.ReadAccess = &readAccess{revoked: true}
	current, e = s.DiscoveryCurrent(ctx, c.Principal{Subject: "issuer:student"}, []string{"course"})
	if e != nil || len(current) != 0 {
		t.Fatal(current, e)
	}
	s.ReadAccess = &readAccess{unavailable: true}
	if _, e = s.DiscoveryCurrent(ctx, c.Principal{Subject: "issuer:student"}, []string{"course"}); !errors.Is(e, c.ErrUnavailable) {
		t.Fatal(e)
	}
	if _, e = s.DiscoveryCurrent(ctx, c.Principal{}, []string{"course"}); !errors.Is(e, c.ErrUnauthenticated) {
		t.Fatal(e)
	}
	page, e := repo.DiscoverySnapshot(ctx, "", 100)
	if e != nil || len(page.Items) != 5 {
		t.Fatal(page, e)
	}
	for _, d := range page.Items {
		if d.Target.ID == "course-other" || d.Target.ID == "teacher" {
			if d.Visible || d.Revision <= first.Version || d.Title != "" {
				t.Fatal(d)
			}
		}
	}
	// The latest event for each published ID carries exactly the snapshot
	// document, including tombstones. Check the whole set to catch extra IDs.
	rows, e := repo.Pool.Query(context.Background(), `SELECT DISTINCT ON (aggregate_id COLLATE "C") payload FROM catalog.outbox_events
 WHERE topic='catalog.discovery.v1' ORDER BY aggregate_id COLLATE "C", (payload->'data'->>'revision')::bigint DESC`)
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var raw []byte
		if e = rows.Scan(&raw); e != nil {
			t.Fatal(e)
		}
		var event map[string]json.RawMessage
		if e = json.Unmarshal(raw, &event); e != nil || len(event) != 7 {
			t.Fatal(string(raw), e)
		}
		var d c.DiscoveryDocument
		if e = json.Unmarshal(event["data"], &d); e != nil || seen >= len(page.Items) {
			t.Fatal(d, e)
		}
		eventDoc, _ := json.Marshal(d)
		snapshotDoc, _ := json.Marshal(page.Items[seen])
		if !bytes.Equal(eventDoc, snapshotDoc) || d.Target.Source != "catalog" || d.Ratings != [5]int{} || d.At.IsZero() {
			t.Fatal(string(eventDoc), string(snapshotDoc))
		}
		if strings.Contains(string(raw), "issuer:") || strings.Contains(string(raw), "private") {
			t.Fatal(string(raw))
		}
		seen++
	}
	if e = rows.Err(); e != nil || seen != len(page.Items) {
		t.Fatal(seen, e)
	}
	// A late validation failure rolls back previously saved objects and their events.
	failed := in
	failed.Revision = 2
	failed.Objects = []c.Object{{ID: "rollback-course", Kind: "course", SchoolID: "school", Name: "Rollback"}}
	failed.Enrollments = []c.Enrollment{{ID: "bad", Subject: "s", SchoolID: "school", CourseID: "missing", TermID: "term1", Active: true}}
	if _, e = s.Import(ctx, p, "bad", failed); e == nil {
		t.Fatal("invalid import accepted")
	}
	if e = repo.Pool.QueryRow(context.Background(), `SELECT count(*) FROM catalog.discovery_history WHERE id='rollback-course'`).Scan(&count); e != nil || count != 0 {
		t.Fatal(count, e)
	}
	if e = repo.Pool.QueryRow(context.Background(), `SELECT count(*) FROM catalog.outbox_events WHERE aggregate_id='rollback-course'`).Scan(&count); e != nil || count != 0 {
		t.Fatal(count, e)
	}
	audits, e := repo.ReadAudit(ctx, a.Request{Scopes: []a.Scope{{School: "school", Group: "*", Module: "catalog"}}, Until: time.Now().Add(time.Minute), Limit: 101})
	if e != nil {
		t.Fatal(e)
	}
	for _, r := range audits.Records {
		if r.Result != "success" {
			t.Fatal(r)
		}
		if strings.Contains(r.Reason, "private") || strings.Contains(r.Reason, "identity@") {
			t.Fatal(r)
		}
	}
}

func TestDiscoverySnapshotStableWithUpdatesLateCommitsAndRetention(t *testing.T) {
	s, p, in := fixture(t)
	ctx := context.Background()
	repo := s.Repo.(*postgres.Repository)
	if _, e := s.Import(ctx, p, "seed", in); e != nil {
		t.Fatal(e)
	}
	// An uncommitted new ID that sorts after page one cannot enter the snapshot later.
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- repo.Transaction(ctx, func(tx c.Transaction) error {
			if e := tx.SaveObject(c.Record{Object: c.Object{ID: "late-teacher", Kind: "teacher", SchoolID: "school", Name: "Late", Revision: 1, UpdatedAt: time.Now()}}); e != nil {
				return e
			}
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case e := <-done:
		t.Fatal(e)
	}
	page, e := repo.DiscoverySnapshot(ctx, "", 1)
	if e != nil || len(page.Items) != 1 || page.Next == "" {
		close(release)
		t.Fatal(page, e)
	}
	firstCursor := page.Next
	close(release)
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if _, e = s.Delete(ctx, p, "teacher", "delete", c.ObjectState{Revision: 1}); e != nil {
		t.Fatal(e)
	}
	seen := map[string]c.DiscoveryDocument{page.Items[0].Target.ID: page.Items[0]}
	for page.Next != "" {
		old := page.Next
		page, e = repo.DiscoverySnapshot(ctx, page.Next, 1)
		if e != nil || page.Next == old {
			t.Fatal(page, e)
		}
		for _, d := range page.Items {
			if _, ok := seen[d.Target.ID]; ok {
				t.Fatal("duplicate")
			}
			seen[d.Target.ID] = d
		}
	}
	if len(seen) != 4 || !seen["teacher"].Visible || seen["teacher"].Revision != 1 {
		t.Fatal(seen)
	}
	fresh, e := repo.DiscoverySnapshot(ctx, "", 100)
	if e != nil || len(fresh.Items) != 5 {
		t.Fatal(fresh, e)
	}
	if _, e = repo.Pool.Exec(context.Background(), `DELETE FROM catalog.discovery_history WHERE id='teacher' AND revision=1`); e != nil {
		t.Fatal(e)
	}
	if _, e = repo.DiscoverySnapshot(ctx, firstCursor, 1); !errors.Is(e, c.ErrUnavailable) {
		t.Fatal("retained history was silently omitted", e)
	}
	if _, e = repo.DiscoverySnapshot(ctx, "bad", 1); e == nil {
		t.Fatal("bad cursor accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = repo.DiscoverySnapshot(cancelled, "", 1); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}

func TestDiscoveryNotificationAndAuditAtomicity(t *testing.T) {
	repo, migration := database(t)
	ctx := context.Background()
	s := &c.Service{Repo: repo, ReadAccess: &readAccess{}}
	p := c.Principal{Subject: "admin", Schools: []string{"school", "elsewhere"}, CanImport: true, CanMaintain: true}
	for _, school := range []string{"school", "elsewhere"} {
		in := c.Import{SchoolID: school, SourceID: "source", Revision: 1, FetchedAt: time.Now(), Objects: []c.Object{{ID: school, Kind: "school", SchoolID: school, Name: school}, {ID: school + "-teacher", Kind: "teacher", SchoolID: school, Name: "Teacher"}}}
		if _, e := s.Import(ctx, p, "seed-"+school, in); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := s.RebuildDirectory(ctx, p, "school", nil); e != nil {
		t.Fatal(e)
	}
	visible, e := s.DiscoveryCurrent(ctx, c.Principal{Subject: "issuer:student"}, []string{"school-teacher", "elsewhere-teacher"})
	if e != nil || len(visible) != 1 || visible[0].Target.ID != "school-teacher" {
		t.Fatal(visible, e)
	}
	listener, e := repo.Pool.Acquire(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Release()
	if _, e = listener.Exec(ctx, `LISTEN catalog_outbox`); e != nil {
		t.Fatal(e)
	}
	if _, e = migration.Exec(context.Background(), `CREATE FUNCTION catalog.fail_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'audit unavailable'; END $$; CREATE TRIGGER fail_audit BEFORE INSERT ON catalog.audit FOR EACH ROW EXECUTE FUNCTION catalog.fail_audit()`); e != nil {
		t.Fatal(e)
	}
	title := "Updated"
	if _, e = s.Correct(ctx, p, "school-teacher", "correct", c.Correction{Revision: 1, Name: &title}); e == nil {
		t.Fatal("audit failure committed")
	}
	var n int
	if e = repo.Pool.QueryRow(context.Background(), `SELECT count(*) FROM catalog.discovery_history WHERE id='school-teacher'`).Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	if e = repo.Pool.QueryRow(context.Background(), `SELECT count(*) FROM catalog.outbox_events WHERE aggregate_id='school-teacher'`).Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	noNotification, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	_, e = listener.Conn().WaitForNotification(noNotification)
	cancel()
	if !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("rollback notified", e)
	}
	if _, e = migration.Exec(context.Background(), `DROP TRIGGER fail_audit ON catalog.audit`); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Correct(ctx, p, "school-teacher", "correct", c.Correction{Revision: 1, Name: &title}); e != nil {
		t.Fatal(e)
	}
	notification, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	notif, e := listener.Conn().WaitForNotification(notification)
	if e == nil && notif.Channel != "catalog_outbox" {
		t.Error(notif)
	}
	if e != nil {
		t.Fatal(e)
	}
	audit, e := repo.ReadAudit(ctx, a.Request{Scopes: []a.Scope{{School: "school", Group: "*", Module: "catalog"}}, Action: "catalog.corrected.v1", Target: "school-teacher", Until: time.Now().Add(time.Minute), Limit: 10})
	if e != nil || len(audit.Records) != 1 || audit.Records[0].Result != "success" || audit.Records[0].Reason != "" {
		t.Fatal(audit, e)
	}
	if e = repo.Transaction(ctx, func(tx c.Transaction) error {
		return tx.Event(c.Event{ID: "unknown-event", Revision: 1, Actor: "admin", Subject: "school-teacher", SchoolID: "school", Type: "unproven", Time: time.Now(), Reason: "identity@example.invalid"})
	}); e != nil {
		t.Fatal(e)
	}
	audit, e = repo.ReadAudit(ctx, a.Request{Scopes: []a.Scope{{School: "school", Group: "*", Module: "catalog"}}, Action: "unproven", Until: time.Now().Add(time.Minute), Limit: 10})
	if e != nil || len(audit.Records) != 1 || audit.Records[0].Result != "unknown" || audit.Records[0].Reason != "" {
		t.Fatal(audit, e)
	}
}
