package catalog_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/httpapi"
	"github.com/StuHelper/stuhelper-catalog/postgres"
)

func teacherDirectoryFixture(t *testing.T) (*c.Service, c.Principal, c.TeacherSiteSnapshot) {
	t.Helper()
	s, p, in := fixture(t)
	p.Subject = "issuer:student"
	for i := range in.Objects {
		if in.Objects[i].Kind == "teacher" {
			in.Objects[i].DepartmentID = "dept"
		}
	}
	for _, id := range []string{"teacher3", "teacher4"} {
		in.Objects = append(in.Objects, c.Object{ID: id, Kind: "teacher", SchoolID: "school", Name: id, DepartmentID: "dept", Aliases: []string{}})
	}
	if _, err := s.Import(context.Background(), p, "seed", in); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Repo.(*postgres.Repository).Pool.Exec(context.Background(), `DELETE FROM catalog.teacher_directory`); err != nil {
		t.Fatal(err)
	}
	s.Repo.(*postgres.Repository).RequireTeacherDirectory = true
	candidates, err := s.TeacherCandidates(context.Background(), p, "school", "", 500)
	if err != nil {
		t.Fatal(err)
	}
	return s, p, c.TeacherSiteSnapshot{CandidateFingerprint: c.TeacherCandidateFingerprint(candidates), SchoolID: "school", SourceID: "official", Revision: 1, ObservedAt: time.Now().UTC(), Matches: []c.TeacherSiteMatch{
		{TeacherID: "teacher2", Name: "teacher2", DepartmentID: "dept", URL: "https://shi.buaa.edu.cn/synthetic2/zh_CN/index.htm"},
		{TeacherID: "teacher3", Name: "teacher3", DepartmentID: "dept", URL: "https://shi.buaa.edu.cn/synthetic3/en/index.htm"},
	}}
}

func TestTeacherDirectoryUnionFiltersEveryReadBeforePagination(t *testing.T) {
	s, p, snapshot := teacherDirectoryFixture(t)
	ctx := context.Background()
	before, err := s.List(ctx, c.Filter{Kind: "teacher", SchoolID: "school", Limit: 10})
	if err != nil || len(before.Items) != 0 {
		t.Fatal("missing markers must fail closed", before, err)
	}
	if result, err := s.RefreshTeachingDirectory(ctx, p, "school"); err != nil || result.Teaching != 2 || result.Eligible != 2 {
		t.Fatal("teaching evidence", result, err)
	}
	if result, err := s.ImportTeacherSites(ctx, p, snapshot); err != nil || result != (c.TeacherDirectoryResult{Teaching: 2, Official: 2, Both: 1, Eligible: 3}) {
		t.Fatal("union", result, err)
	}
	for _, query := range []string{"", "teacher"} {
		page, err := s.ReadList(ctx, p, c.Filter{Kind: "teacher", Query: query, IncludeInactive: true, Limit: 2})
		if err != nil || len(page.Items) != 2 || page.Items[1].ID != "teacher2" || page.Next == "" || page.Next == "teacher2" {
			t.Fatal("first page", page, err)
		}
		page, err = s.ReadList(ctx, p, c.Filter{Kind: "teacher", Query: query, After: page.Next, IncludeInactive: true, Limit: 2})
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != "teacher3" || page.Next != "" {
			t.Fatal("next page", page, err)
		}
	}
	for _, id := range []string{"teacher", "teacher2", "teacher3"} {
		if _, err := s.Read(ctx, p, id); err != nil {
			t.Fatal("marked teacher missing", err)
		}
	}
	if _, err := s.Read(ctx, p, "teacher4"); !errors.Is(err, c.ErrNotFound) {
		t.Fatal("unmarked detail", err)
	}
	if _, err := s.ReadSummary(ctx, p, "teacher4"); !errors.Is(err, c.ErrNotFound) {
		t.Fatal("unmarked summary", err)
	}
	if _, err := s.ReadResolution(ctx, p, "teacher4"); !errors.Is(err, c.ErrNotFound) {
		t.Fatal("unmarked resolution", err)
	}
	lookup, err := s.ReadLookup(ctx, p, []string{"teacher3", "teacher4"})
	if err != nil || len(lookup.Items) != 1 || len(lookup.MissingIDs) != 1 || lookup.MissingIDs[0] != "teacher4" {
		t.Fatal("lookup", lookup, err)
	}
	current, err := s.DiscoveryCurrent(ctx, p, []string{"teacher", "teacher2", "teacher3", "teacher4"})
	if err != nil || len(current) != 3 {
		t.Fatal("stale search hits", current, err)
	}
	filtered, err := s.ReadList(ctx, p, c.Filter{Kind: "teacher", CourseID: "course", Limit: 10})
	if err != nil || len(filtered.Items) != 2 {
		t.Fatal("related teacher options", filtered, err)
	}
	summary, err := s.ReadSummary(ctx, p, "course")
	if err != nil || summary.TeacherCount != 2 {
		t.Fatal("teacher count", summary, err)
	}
	// A source import updates teaching markers in the same transaction.
	_, err = s.Import(ctx, p, "new-relation", c.Import{SchoolID: "school", SourceID: "approved-source", Revision: 2, FetchedAt: time.Now(),
		Objects: []c.Object{{ID: "assignment4", Kind: "assignment", SchoolID: "school", Name: "assignment4", ClassID: "class1", TeacherID: "teacher4"}}})
	if err != nil {
		t.Fatal(err)
	}
	summary, err = s.ReadSummary(ctx, p, "course")
	if err != nil || summary.TeacherCount != 3 {
		t.Fatal("import did not update teacher count", summary, err)
	}
	if result, err := s.RefreshTeachingDirectory(ctx, p, "school"); err != nil || result.Eligible != 4 {
		t.Fatal("periodic teaching refresh", result, err)
	}
	h := httpapi.Handler{Service: s, Authenticate: func(*http.Request) (c.Principal, error) { return c.Principal{}, nil }}.Routes()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/catalog/objects?kind=teacher", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatal("anonymous", w.Code)
	}
}

func TestTeacherSitesAtomicReplayRevocationAndChangedIdentity(t *testing.T) {
	s, p, snapshot := teacherDirectoryFixture(t)
	ctx := context.Background()
	if _, err := s.RefreshTeachingDirectory(ctx, p, "school"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := s.ImportTeacherSites(ctx, p, snapshot); errs <- err }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal("concurrent replay", err)
		}
	}
	db := s.Repo.(*postgres.Repository).Pool
	var audits int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM catalog.audit WHERE data->>'Type'='catalog.teacher-sites.refreshed.v1' OR data->>'type'='catalog.teacher-sites.refreshed.v1'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatal("one import audit", audits, err)
	}
	conflict := snapshot
	conflict.Matches = nil
	if _, err := s.ImportTeacherSites(ctx, p, conflict); !errors.Is(err, c.ErrConflict) {
		t.Fatal("same revision changed content", err)
	}
	bad := snapshot
	bad.Revision++
	bad.Matches = []c.TeacherSiteMatch{{TeacherID: "teacher3", Name: "wrong", DepartmentID: "dept", URL: snapshot.Matches[0].URL}}
	if _, err := s.ImportTeacherSites(ctx, p, bad); !errors.Is(err, c.ErrConflict) {
		t.Fatal("stale matching facts", err)
	}
	if _, err := s.Read(ctx, p, "teacher3"); err != nil {
		t.Fatal("failed refresh removed old evidence", err)
	}
	teacher, _ := s.Get(ctx, "teacher3")
	name := "changed"
	if _, err := s.Correct(ctx, p, "teacher3", "rename", c.Correction{Revision: teacher.Revision, Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(ctx, p, "teacher3"); !errors.Is(err, c.ErrNotFound) {
		t.Fatal("old name match still visible", err)
	}
	if current, err := s.DiscoveryCurrent(ctx, p, []string{"teacher3"}); err != nil || len(current) != 0 {
		t.Fatal("renamed stale search result", current, err)
	}
	conflict.Revision = 3
	candidates, err := s.TeacherCandidates(ctx, p, "school", "", 500)
	if err != nil {
		t.Fatal(err)
	}
	conflict.CandidateFingerprint = c.TeacherCandidateFingerprint(candidates)
	if result, err := s.ImportTeacherSites(ctx, p, conflict); err != nil || result.Eligible != 2 || result.Official != 0 {
		t.Fatal("official revocation must preserve teaching", result, err)
	}
	if _, err := s.ImportTeacherSites(ctx, p, snapshot); !errors.Is(err, c.ErrConflict) {
		t.Fatal("old revision revived evidence", err)
	}
	if _, err := s.ImportTeacherSites(ctx, c.Principal{Subject: "outsider", Schools: []string{"elsewhere"}, CanImport: true}, snapshot); !errors.Is(err, c.ErrForbidden) {
		t.Fatal("cross-school write", err)
	}
	if _, err := s.TeacherCandidates(ctx, c.Principal{Subject: "reader"}, "school", "", 10); !errors.Is(err, c.ErrForbidden) {
		t.Fatal("private candidate access", err)
	}
}

func TestTeacherDirectoryKeepsAuthorizedMaintenanceOfHiddenTeachers(t *testing.T) {
	s, p, _ := teacherDirectoryFixture(t)
	ctx := context.Background()
	hidden, err := s.AdminRead(ctx, p, "teacher4")
	if err != nil || hidden.ID != "teacher4" {
		t.Fatal("maintenance cannot inspect hidden record", hidden, err)
	}
	if _, err := s.Read(ctx, p, "teacher4"); !errors.Is(err, c.ErrNotFound) {
		t.Fatal("maintenance filter leaked into public context", err)
	}
	page, err := s.AdminList(ctx, p, c.Filter{Kind: "teacher", SchoolID: "school", Limit: 10})
	if err != nil || len(page.Items) != 4 {
		t.Fatal("maintenance list", page, err)
	}
	changed, err := s.SetState(ctx, p, "teacher4", "hide", c.ObjectState{Revision: hidden.Revision, Inactive: true})
	if err != nil || !changed.Inactive {
		t.Fatal("maintenance cannot deactivate hidden record", changed, err)
	}
	source, _ := s.AdminRead(ctx, p, "teacher3")
	target, _ := s.AdminRead(ctx, p, "teacher")
	in := c.MergeInput{TargetID: target.ID, SourceRevision: source.Revision, TargetRevision: target.Revision}
	preview, err := s.PreviewMerge(ctx, p, source.ID, in)
	if err != nil {
		t.Fatal("maintenance cannot preview hidden duplicate", err)
	}
	in.PreviewToken = preview.PreviewToken
	if _, err := s.Merge(ctx, p, source.ID, "merge", in); err != nil {
		t.Fatal("maintenance cannot merge hidden duplicate", err)
	}
	if _, err := s.AdminRead(ctx, c.Principal{Subject: "reader"}, "teacher4"); !errors.Is(err, c.ErrForbidden) {
		t.Fatal("unprivileged maintenance read", err)
	}
	// Ordinary source import remains possible while public reads require markers.
	if _, err := s.Import(ctx, p, "hidden-import", c.Import{SchoolID: "school", SourceID: "approved-source", Revision: 2, FetchedAt: time.Now(), Objects: []c.Object{
		{ID: "teacher5", Kind: "teacher", SchoolID: "school", Name: "teacher5", DepartmentID: "dept"},
	}}); err != nil {
		t.Fatal("source import of unmarked teacher", err)
	}
	if _, err := s.Read(ctx, p, "teacher5"); !errors.Is(err, c.ErrNotFound) {
		t.Fatal("source import bypassed public marker", err)
	}
}

func TestMaintenanceTeacherBatchPreservesScopeAndAliases(t *testing.T) {
	s, p, _ := teacherDirectoryFixture(t)
	ctx := t.Context()
	ids := []string{"teacher4", "teacher", "teacher4"}
	if rows, err := s.AdminResolveTeachers(ctx, c.Principal{Subject: "reader"}, "school", ids); !errors.Is(err, c.ErrForbidden) || rows != nil {
		t.Fatalf("unprivileged batch: %v", err)
	}
	if rows, err := s.AdminResolveTeachers(ctx, p, "outside", ids); !errors.Is(err, c.ErrForbidden) || rows != nil {
		t.Fatalf("outside school: %v", err)
	}
	if rows, err := s.ResolvePublicBatch(ctx, "school", "teacher", ids); !errors.Is(err, c.ErrNotFound) || rows != nil {
		t.Fatalf("public read of hidden teacher: %v", err)
	}
	got, err := s.AdminResolveTeachers(ctx, p, "school", ids)
	if err != nil || len(got) != 2 {
		t.Fatalf("authorized batch size=%d err=%v", len(got), err)
	}
	for _, id := range ids {
		want, err := s.AdminResolution(ctx, p, id)
		if err != nil || !reflect.DeepEqual(got[id], want) {
			t.Fatalf("batch differs from single lookup for %s: %v", id, err)
		}
	}
	if rows, err := s.AdminResolveTeachers(ctx, p, "school", []string{"teacher", "missing"}); !errors.Is(err, c.ErrNotFound) || rows != nil {
		t.Fatalf("partial batch: %v", err)
	}
	if _, err := s.AdminResolveTeachers(ctx, p, "school", make([]string, 101)); !errors.Is(err, c.ErrInput) {
		t.Fatalf("oversized batch: %v", err)
	}
}

func TestTeacherSiteSnapshotRejectsConcurrentHomonym(t *testing.T) {
	s, p, snapshot := teacherDirectoryFixture(t)
	ctx := context.Background()
	if _, err := s.Import(ctx, p, "new-homonym", c.Import{SchoolID: "school", SourceID: "approved-source", Revision: 2, FetchedAt: time.Now(), Objects: []c.Object{
		{ID: "new-teacher", Kind: "teacher", SchoolID: "school", Name: "teacher3", DepartmentID: "dept"},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportTeacherSites(ctx, p, snapshot); !errors.Is(err, c.ErrConflict) {
		t.Fatal("candidate set changed after unique matching", err)
	}
	var official int
	if err := s.Repo.(*postgres.Repository).Pool.QueryRow(context.Background(), `SELECT count(*) FROM catalog.teacher_directory WHERE official`).Scan(&official); err != nil || official != 0 {
		t.Fatal("stale match wrote official evidence", official, err)
	}
}
