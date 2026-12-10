package catalog_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/auditquery"
	"github.com/StuHelper/stuhelper-catalog/postgres"
)

func TestTeacherRefreshScheduleUsesTheLiveWindowAndRevision(t *testing.T) {
	s, admin, seed := fixture(t)
	ctx := context.Background()
	if _, err := s.Import(ctx, admin, "seed", seed); err != nil {
		t.Fatal(err)
	}
	s.TeacherRefreshScheduleSchools = []string{"school"}
	admin.CanManageTeacherRefreshSchedule = true
	worker := c.Principal{Subject: "urn:stuhelper:maintenance:fixture", Schools: []string{"school"}, CanImport: true, CanRefreshTeacherSites: true}
	now := time.Date(2026, 11, 1, 3, 31, 0, 0, time.UTC)
	s.Clock = func() time.Time { return now }
	assertSkipped := func() {
		t.Helper()
		if run, err := s.QueueScheduledTeacherRefresh(ctx, worker, "school"); err != nil || run != nil {
			t.Fatalf("scheduled refresh should skip: %+v %v", run, err)
		}
	}
	assertSkipped()
	plan, err := s.ReadTeacherRefreshSchedule(ctx, admin, "school")
	if err != nil || plan.Policy.Enabled || plan.Revision != 0 || plan.TimeZone != "Asia/Shanghai" {
		t.Fatalf("initial schedule: %+v %v", plan, err)
	}
	if _, err := s.ReadTeacherRefreshSchedule(ctx, worker, "school"); !errors.Is(err, c.ErrForbidden) {
		t.Fatalf("worker read management schedule without permission: %v", err)
	}
	update := c.TeacherRefreshScheduleInput{ExpectedRevision: 0, Policy: c.TeacherRefreshSchedulePolicy{
		Enabled: true, Days: []int{16, 1, 15}, StartMinute: 690, WindowMinutes: 15,
	}}
	plan, err = s.SetTeacherRefreshSchedule(ctx, admin, "school", "publish", update)
	if err != nil || plan.Revision != 1 {
		t.Fatalf("publish: %+v %v", plan, err)
	}
	if replay, err := s.SetTeacherRefreshSchedule(ctx, admin, "school", "publish", update); err != nil || replay.Revision != 1 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	if _, err = s.SetTeacherRefreshSchedule(ctx, admin, "school", "stale", update); !errors.Is(err, c.ErrConflict) {
		t.Fatalf("stale revision accepted: %v", err)
	}
	assertSkipped() // The first window started before publication.
	now = time.Date(2026, 11, 15, 3, 29, 59, 0, time.UTC)
	assertSkipped()
	now = now.Add(time.Second)
	var queued atomic.Int64
	var callers sync.WaitGroup
	for range 6 {
		callers.Go(func() {
			run, err := s.QueueScheduledTeacherRefresh(ctx, worker, "school")
			if err != nil {
				t.Error(err)
			} else if run != nil {
				if run.Mode != "incremental" || run.Trigger != "scheduled" {
					t.Errorf("wrong scheduled run: %+v", run)
				}
				queued.Add(1)
			}
		})
	}
	callers.Wait()
	if queued.Load() != 1 {
		t.Fatalf("concurrent ticks queued %d times", queued.Load())
	}
	update.ExpectedRevision = 1
	update.Policy.Enabled = false
	if _, err = s.SetTeacherRefreshSchedule(ctx, admin, "school", "pause", update); err != nil {
		t.Fatal(err)
	}
	if run, err := s.ClaimTeacherRefresh(ctx, worker, "school"); err != nil || run != nil {
		t.Fatalf("worker claimed a paused schedule: %+v %v", run, err)
	}
	assertSkipped()
	update.ExpectedRevision = 2
	update.Policy.Enabled = true
	if _, err = s.SetTeacherRefreshSchedule(ctx, admin, "school", "resume", update); err != nil {
		t.Fatal(err)
	}
	now = now.AddDate(0, 0, 1)
	assertSkipped()
	if _, err := s.QueueTeacherRefresh(ctx, worker, "school", "incremental", "scheduled", "old-operator-key"); !errors.Is(err, c.ErrInput) {
		t.Fatalf("obsolete scheduling entry bypassed monthly dedupe: %v", err)
	}
	if _, err := s.QueueTeacherRefresh(ctx, worker, "school", "full", "manual", "manual-after-pause"); err != nil {
		t.Fatalf("paused scheduled job blocked manual refresh: %v", err)
	}
	now = time.Date(2026, 12, 1, 3, 30, 0, 0, time.UTC)
	if run, err := s.QueueScheduledTeacherRefresh(ctx, worker, "school"); err != nil || run == nil {
		t.Fatalf("next month did not queue: %+v %v", run, err)
	}
	now = now.Add(15 * time.Minute)
	if run, err := s.ClaimTeacherRefresh(ctx, worker, "school"); err != nil || run != nil {
		t.Fatalf("worker claimed after the window closed: %+v %v", run, err)
	}
	assertSkipped()
	now = time.Date(2027, 1, 1, 3, 30, 0, 0, time.UTC)
	if run, err := s.QueueScheduledTeacherRefresh(ctx, worker, "school"); err != nil || run == nil {
		t.Fatalf("approved window did not queue: %+v %v", run, err)
	}
	if run, err := s.ClaimTeacherRefresh(ctx, worker, "school"); err != nil || run == nil || run.Status != "running" {
		t.Fatalf("worker could not claim in the approved window: %+v %v", run, err)
	}
	audits, err := s.Repo.(*postgres.Repository).ReadAudit(ctx, auditquery.Request{
		Scopes: []auditquery.Scope{{School: "school", Group: "*", Module: "catalog"}},
		Actor:  admin.Subject, Target: "teacher-refresh-schedule/school", Action: "catalog.teacher-sites.refresh-schedule-updated.v1",
		Limit: 10, Until: now.AddDate(0, 0, 1),
	})
	if err != nil || len(audits.Records) != 3 {
		t.Fatalf("expected one audit per policy revision: %+v %v", audits, err)
	}
	events := listPendingCatalogOutbox(t, s.Repo.(*postgres.Repository))
	var revisions []int64
	for _, event := range events {
		if event.Type == "catalog.teacher-sites.refresh-schedule-updated.v1" {
			revisions = append(revisions, event.Data.Revision)
		}
	}
	if err != nil || len(revisions) != 3 || revisions[0] != 1 || revisions[1] != 2 || revisions[2] != 3 {
		t.Fatalf("expected one outbox event per revision: %v %v", revisions, err)
	}
}

func TestTeacherRefreshScheduleHTTPRequiresPermissionAndAuthorizedSchool(t *testing.T) {
	s, admin, seed := fixture(t)
	if _, err := s.Import(context.Background(), admin, "seed", seed); err != nil {
		t.Fatal(err)
	}
	s.TeacherRefreshScheduleSchools = []string{"school"}
	actor := admin
	handler := httpHandlerForTest(s, func() c.Principal { return actor })
	const path = "/api/v1/catalog/admin/schools/school/teacher-sites/refresh-schedule"
	const input = `{"expected_revision":0,"policy":{"enabled":true,"days":[1],"start_minute":690,"window_minutes":15}}`
	for _, check := range []struct {
		method, path, key, body string
		status                  int
	}{
		{http.MethodGet, path, "", "", http.StatusForbidden},
		{http.MethodPut, path, "update", input, http.StatusForbidden},
	} {
		if status, body := serveJSONRequest(handler, check.method, check.path, check.key, check.body); status != check.status {
			t.Fatalf("initial authorization: %d %s", status, body)
		}
	}
	actor.CanManageTeacherRefreshSchedule = true
	actor.Schools = append(actor.Schools, "unwired")
	if status, body := serveJSONRequest(handler, http.MethodGet, "/api/v1/catalog/admin/schools/unwired/teacher-sites/refresh-schedule", "", ""); status != http.StatusForbidden {
		t.Fatalf("unwired school: %d %s", status, body)
	}
	if status, body := serveJSONRequest(handler, http.MethodPut, path, "update", input); status != http.StatusOK {
		t.Fatalf("publish schedule: %d %s", status, body)
	}
}
