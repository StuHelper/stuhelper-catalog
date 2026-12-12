package catalog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/httpapi"
	"github.com/StuHelper/stuhelper-catalog/postgres"
)

// This distribution mirrors the production catalog cardinalities without
// copying names, identifiers, accounts, enrollments or any other source data.
const directoryScaleSeed = `WITH sizes(kind,row_count) AS (VALUES
 ('course',21206),('teacher',22964),('term_course',56653),('class',133384),
 ('assignment',163283),('schedule',159448),('department',125),('term',73),
 ('category',63),('nature',5),('school',1)
), records AS (
 SELECT kind,n,kind||'-'||lpad(n::text,6,'0') AS id,
 CASE WHEN kind='course' THEN '工程数学课程' WHEN kind='teacher' THEN '合成教师' ELSE kind END || n AS name,
 CASE WHEN kind IN ('course','teacher','class','term_course') THEN 'department-'||lpad((n%125+1)::text,6,'0') ELSE '' END AS department_id,
 CASE WHEN kind IN ('class','term_course') THEN 'category-'||lpad((n%63+1)::text,6,'0') ELSE '' END AS category_id,
 CASE WHEN kind IN ('class','term_course') THEN 'nature-'||lpad((n%5+1)::text,6,'0') ELSE '' END AS nature_id,
 CASE WHEN kind='term_course' THEN 'course-'||lpad(((n-1)%21206+1)::text,6,'0') ELSE '' END AS course_id,
 CASE WHEN kind='term_course' THEN 'term-'||lpad(((n-1)/21206+1)::text,6,'0') ELSE '' END AS term_id,
 CASE WHEN kind='class' THEN 'term_course-'||lpad(((n-1)%56653+1)::text,6,'0') ELSE '' END AS term_course_id,
 CASE WHEN kind IN ('assignment','schedule') THEN 'class-'||lpad(((n-1)%133384+1)::text,6,'0') ELSE '' END AS class_id,
 CASE WHEN kind='assignment' THEN 'teacher-'||lpad(((n-1)%22964+1)::text,6,'0') ELSE '' END AS teacher_id
 FROM sizes CROSS JOIN LATERAL generate_series(1,sizes.row_count) AS seq(n)
), objects AS (
 SELECT *,jsonb_build_object('id',id,'kind',kind,'school_id','school-000001','name',name,'code','code-'||n,
 'department_id',department_id,'category_id',category_id,'nature_id',nature_id,'course_id',course_id,
 'term_id',term_id,'term_course_id',term_course_id,'class_id',class_id,'teacher_id',teacher_id,
 'aliases',jsonb_build_array('旧名称'||name)) AS object FROM records
)
INSERT INTO catalog.objects SELECT id,'school-000001',kind,name,department_id,category_id,nature_id,course_id,term_id,term_course_id,class_id,teacher_id,jsonb_build_object('object',object) FROM objects;
INSERT INTO catalog.history SELECT id,1,data FROM catalog.objects;
ANALYZE catalog.objects; ANALYZE catalog.redirects;`

func TestDirectoryTeacherSkewedAssignmentScale(t *testing.T) {
	repo, migration := database(t)
	// Real rosters contain many directory teachers and courses with no current
	// assignments. Concentrate the same number of edges on fewer active targets,
	// so the planner cannot rely on the uniform baseline's selectivity.
	seed := strings.NewReplacer("((n-1)%21206+1)", "((n-1)%3000+1)", "(n-1)/21206", "(n-1)/3000", "((n-1)%22964+1)", "(((n-1)%133384)%56653%3000+1+((n-1)/133384)*3000)").Replace(directoryScaleSeed)
	if _, err := migration.Exec(context.Background(), seed); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(context.Background(), migration); err != nil {
		t.Fatal(err)
	}
	migration.Close()
	s := &c.Service{Repo: repo}
	for _, f := range []c.Filter{
		{Kind: "course", SchoolID: "school-000001", TeacherID: "teacher-000003", Limit: 20},
		{Kind: "course", SchoolID: "school-000001", TeacherID: "teacher-000003", DepartmentID: "department-000004", CategoryID: "category-000004", NatureID: "nature-000004", Limit: 20},
	} {
		call, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		start := time.Now()
		page, err := s.List(call, f)
		cancel()
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != "course-000003" {
			t.Fatalf("teacher page with nonuniform relations: count=%d duration=%s error=%v", len(page.Items), time.Since(start), err)
		}
		t.Logf("skewed assignments: combined=%t returned=%d duration=%s", f.DepartmentID != "", len(page.Items), time.Since(start))
	}
}

func TestDirectoryFilterProductionScale(t *testing.T) {
	repo, migration := database(t)
	// Exercise upgrading an existing production-sized table, not only new DDL.
	if _, err := migration.Exec(context.Background(), `DROP INDEX catalog.catalog_department_filter, catalog.catalog_category_filter, catalog.catalog_nature_filter, catalog.catalog_name_tokens, catalog.catalog_course_name_tokens, catalog.catalog_teacher_name_tokens, catalog.catalog_offering_course_lookup, catalog.catalog_class_offering_lookup, catalog.catalog_class_directory_lookup, catalog.catalog_offering_directory_lookup; DROP FUNCTION catalog.search_tokens(jsonb); DROP TABLE catalog.goose_db_version, catalog.schema_migration_checksums`); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(context.Background(), directoryScaleSeed); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := postgres.Migrate(context.Background(), migration); err != nil {
		t.Fatal(err)
	}
	t.Logf("existing-table index migration: %s", time.Since(start))
	if err := postgres.Migrate(context.Background(), migration); err != nil {
		t.Fatal("migration replay", err)
	}
	var objects, history int
	if err := migration.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM catalog.objects),(SELECT count(*) FROM catalog.history)`).Scan(&objects, &history); err != nil || objects != 557205 || history != 557205 {
		t.Fatal("migration changed business rows", objects, history, err)
	}
	// Deployment migrations run in a separate command that exits before serving
	// traffic. Close its analysis session before measuring the runtime pool.
	migration.Close()
	limitPoolConns(t, repo, 3)
	s := &c.Service{Repo: repo}
	ctx := context.Background()
	for _, kind := range []string{"course", "teacher"} {
		for _, name := range []string{"list", "department", "category", "nature", "combined", "department-category", "department-nature", "category-nature", "teacher", "teacher-combined", "short2-search", "short-search", "long-search", "missing-search", "combined-search", "missing-department"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				f := c.Filter{Kind: kind, SchoolID: "school-000001", Limit: 20}
				switch name {
				case "department":
					f.DepartmentID = "department-000003"
				case "category":
					f.CategoryID = "category-000003"
				case "nature":
					f.NatureID = "nature-000003"
				case "combined":
					f.DepartmentID = "department-000003"
					f.CategoryID = "category-000003"
					f.NatureID = "nature-000003"
				case "department-category":
					f.DepartmentID = "department-000003"
					f.CategoryID = "category-000003"
				case "department-nature":
					f.DepartmentID = "department-000003"
					f.NatureID = "nature-000003"
				case "category-nature":
					f.CategoryID = "category-000003"
					f.NatureID = "nature-000003"
				case "teacher":
					f.TeacherID = "teacher-000003"
				case "teacher-combined":
					f.TeacherID = "teacher-000003"
					f.DepartmentID = "department-000004"
					f.CategoryID = "category-000004"
					f.NatureID = "nature-000004"
				case "short2-search":
					f.Query = "数学"
				case "short-search":
					f.Query = "学"
				case "long-search":
					f.Query = "数学课"
				case "missing-search":
					f.Query = "不存在的合成名称"
				case "combined-search":
					f.DepartmentID = "department-000003"
					f.Query = "学"
				case "missing-department":
					f.DepartmentID = "department-not-found"
				}
				timings := make([]float64, 50)
				var mu sync.Mutex
				failures := 0
				var wg sync.WaitGroup
				for worker := 0; worker < 5; worker++ {
					wg.Go(func() {
						for i := worker; i < len(timings); i += 5 {
							call, cancel := context.WithTimeout(ctx, 3*time.Second)
							start := time.Now()
							page, err := s.List(call, f)
							timings[i] = float64(time.Since(start).Microseconds()) / 1000
							cancel()
							if err != nil || len(page.Items) > 20 {
								mu.Lock()
								failures++
								mu.Unlock()
							}
							for _, o := range page.Items {
								if o.SchoolID != f.SchoolID || o.Kind != kind {
									mu.Lock()
									failures++
									mu.Unlock()
								}
							}
						}
					})
				}
				wg.Wait()
				sort.Float64s(timings)
				t.Logf("557205 objects and history rows, 5 workers/3 connections, n=50 p95=%.3fms max=%.3fms failures=%d", timings[47], timings[49], failures)
				if failures != 0 {
					t.Fatalf("bounded indexed page failed %d requests", failures)
				}
			})
		}
	}
}

func TestDirectorySearchLiteralUnicodeAliasesAndMigration(t *testing.T) {
	s, p, in := fixture(t)
	ctx := context.Background()
	in.Objects = append(in.Objects, c.Object{ID: "literal", Kind: "course", SchoolID: "school", Name: "数学%_\\AB", Code: "literal-27", Aliases: []string{"量子力学", "旧名"}}, c.Object{ID: "boundaries", Kind: "course", SchoolID: "school", Name: "甲乙", Code: "丙丁", Aliases: []string{"戊己", "庚辛"}})
	if _, err := s.Import(ctx, p, "literal-seed", in); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"数", "数学", "%_\\a", "量子", "literal-27", "旧名"} {
		page, err := s.List(ctx, c.Filter{Kind: "course", Query: q, Limit: 20})
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != "literal" {
			t.Fatalf("literal %q: %+v %v", q, page, err)
		}
	}
	for _, q := range []string{"乙丙", "己庚", "甲丁", "数学_"} {
		page, err := s.List(ctx, c.Filter{Kind: "course", Query: q, Limit: 20})
		if err != nil || len(page.Items) != 0 {
			t.Fatalf("substring recheck %q: %+v %v", q, page, err)
		}
	}
	// Runtime identity can use the index function but cannot execute the migration.
	db := s.Repo.(*postgres.Repository).Pool
	if err := postgres.Migrate(ctx, db); err == nil {
		t.Fatal("runtime executed migration")
	}
	h := httpapi.Handler{Service: s, Authenticate: func(*http.Request) (c.Principal, error) { return c.Principal{Subject: "issuer:student"}, nil }}.Routes()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/catalog/objects?kind=course&q=literal-27&limit=1", nil))
	if rr.Code != 200 {
		t.Fatal(rr.Code)
	}
	var page c.Page
	if err := json.Unmarshal(rr.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "literal" {
		t.Fatal("HTTP query did not apply the search filter")
	}
	if strings.Contains(rr.Body.String(), "search_tokens") {
		t.Fatal("index leaked into public response")
	}
}

func TestDirectoryClassificationsCannotMixTeachingClasses(t *testing.T) {
	s, p, in := fixture(t)
	ctx := context.Background()
	// Existing classes carry a different term/category combination. A new class
	// supplies only the other department; independently matching fields must not
	// turn into a matching combined row.
	in.Objects = append(in.Objects, c.Object{ID: "other-dept", Kind: "department", SchoolID: "school", Name: "Other"}, c.Object{ID: "other-category", Kind: "category", SchoolID: "school", Name: "Other"}, c.Object{ID: "other-class", Kind: "class", SchoolID: "school", Name: "Other", TermCourseID: "offering1", DepartmentID: "other-dept", CategoryID: "other-category"})
	if _, err := s.Import(ctx, p, "same-class-seed", in); err != nil {
		t.Fatal(err)
	}
	for _, f := range []c.Filter{{Kind: "course", DepartmentID: "other-dept", CategoryID: "seminar", Limit: 20}, {Kind: "course", DepartmentID: "dept", CategoryID: "other-category", Limit: 20}} {
		page, err := s.List(ctx, f)
		if err != nil || len(page.Items) != 0 {
			t.Fatalf("mixed classifications: %+v %v", page, err)
		}
	}
	page, err := s.List(ctx, c.Filter{Kind: "course", DepartmentID: "other-dept", CategoryID: "other-category", Limit: 20})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(fmt.Sprint(page), err)
	}
}

func TestDirectoryTeacherClassificationsCannotMixClasses(t *testing.T) {
	s, p, in := fixture(t)
	ctx := context.Background()
	in.Objects = append(in.Objects,
		c.Object{ID: "teacher-other-dept", Kind: "department", SchoolID: "school", Name: "Other department"},
		c.Object{ID: "teacher-other-category", Kind: "category", SchoolID: "school", Name: "Other category"},
		c.Object{ID: "teacher-other-class", Kind: "class", SchoolID: "school", Name: "Other class", TermCourseID: "offering1", DepartmentID: "teacher-other-dept", CategoryID: "teacher-other-category"},
		c.Object{ID: "teacher-other-assignment", Kind: "assignment", SchoolID: "school", Name: "Other assignment", ClassID: "teacher-other-class", TeacherID: "teacher"},
	)
	if _, err := s.Import(ctx, p, "teacher-class-seed", in); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		teacher, department, category, nature string
		count                                 int
	}{
		{"teacher", "dept", "seminar", "optional", 1},
		{"teacher", "teacher-other-dept", "teacher-other-category", "", 1},
		{"teacher", "teacher-other-dept", "seminar", "", 0},
		{"teacher2", "teacher-other-dept", "", "", 0},
	} {
		page, err := s.List(ctx, c.Filter{Kind: "course", SchoolID: "school", TeacherID: test.teacher, DepartmentID: test.department, CategoryID: test.category, NatureID: test.nature, Limit: 20})
		if err != nil || len(page.Items) != test.count || len(page.Items) == 1 && page.Items[0].ID != "course" {
			t.Fatalf("teacher and classifications must match one assigned class: count=%d expected=%d error=%v", len(page.Items), test.count, err)
		}
	}
}

func TestDirectoryBroadCategoryPrefixFallbackKeepsCursor(t *testing.T) {
	s, p, in := fixture(t)
	in.Objects = append(in.Objects, c.Object{ID: "z-prefix-course", Kind: "course", SchoolID: "school", Name: "Later matching course", CategoryID: "seminar"})
	if _, err := s.Import(context.Background(), p, "broad-prefix-seed", in); err != nil {
		t.Fatal(err)
	}
	// More than 4096 matching classes select the prefix path, while unrelated
	// courses fill all 512 positions before either matching course. The complete
	// fallback must preserve matches, ordering and the caller's page cursor.
	db := s.Repo.(*postgres.Repository).Pool
	_, err := db.Exec(context.Background(), `WITH extra(kind,n) AS (
 SELECT 'course',n FROM generate_series(1,600) n UNION ALL SELECT 'class',n FROM generate_series(1,4500) n
 ), rows AS (
 SELECT kind,CASE WHEN kind='course' THEN 'a-prefix-' ELSE 'prefix-class-' END||lpad(n::text,5,'0') AS id,
 CASE WHEN kind='class' THEN 'seminar' ELSE '' END AS category_id,
 CASE WHEN kind='class' THEN 'offering1' ELSE '' END AS term_course_id FROM extra
 ) INSERT INTO catalog.objects(id,school_id,kind,name,department_id,category_id,nature_id,course_id,term_id,term_course_id,class_id,teacher_id,data)
 SELECT id,'school',kind,id,'',category_id,'','','',term_course_id,'','',jsonb_build_object('object',jsonb_build_object('id',id,'school_id','school','kind',kind,'name',id,'category_id',category_id,'term_course_id',term_course_id,'aliases',jsonb_build_array())) FROM rows`)
	if err != nil {
		t.Fatal(err)
	}
	filter := c.Filter{Kind: "course", SchoolID: "school", CategoryID: "seminar", Limit: 1}
	for _, expected := range []string{"course", "z-prefix-course"} {
		page, err := s.List(context.Background(), filter)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != expected {
			t.Fatalf("broad category lost its page: expected=%s page=%+v error=%v", expected, page, err)
		}
		if expected == "course" && page.Next != "course" || expected == "z-prefix-course" && page.Next != "" {
			t.Fatal("broad category cursor differs", page.Next)
		}
		filter.After = page.Next
	}
}

func TestDirectoryListPoolDeadlineReturnsUnavailable(t *testing.T) {
	s, p, in := fixture(t)
	if _, err := s.Import(context.Background(), p, "pool-seed", in); err != nil {
		t.Fatal(err)
	}
	db := limitPoolConns(t, s.Repo.(*postgres.Repository), 1)
	held, err := db.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			held.Release()
		}
	}()
	h := httpapi.Handler{Service: s, Authenticate: func(*http.Request) (c.Principal, error) { return c.Principal{Subject: "issuer:student"}, nil }}.Routes()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/catalog/objects?kind=course&limit=20", nil).WithContext(ctx))
	assertCatalogProblem(t, rr, 503, "unavailable")
	if db.Stat().EmptyAcquireCount() == 0 && db.Stat().CanceledAcquireCount() == 0 {
		t.Fatal("test did not reach the pool queue")
	}
	held.Release()
	released = true
	page, err := s.List(context.Background(), c.Filter{Kind: "course", Limit: 20})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("canceled wait damaged subsequent queries", err)
	}
}

func TestDirectorySearchPrefixFallsBackWithoutLosingPagination(t *testing.T) {
	s, p, in := fixture(t)
	ctx := context.Background()
	for i := 0; i < 200; i++ {
		name := "filler"
		if i < 19 || i == 180 || i == 190 {
			name = "popular"
		}
		in.Objects = append(in.Objects, c.Object{ID: fmt.Sprintf("prefix-%03d", i), Kind: "course", SchoolID: "school", Name: name})
	}
	if _, err := s.Import(ctx, p, "prefix-seed", in); err != nil {
		t.Fatal(err)
	}
	first, err := s.List(ctx, c.Filter{Kind: "course", Query: "popular", Limit: 20})
	if err != nil || len(first.Items) != 20 || first.Next != "prefix-180" {
		t.Fatalf("late match lost: %+v %v", first, err)
	}
	second, err := s.List(ctx, c.Filter{Kind: "course", Query: "popular", After: first.Next, Limit: 20})
	if err != nil || len(second.Items) != 1 || second.Items[0].ID != "prefix-190" || second.Next != "" {
		t.Fatalf("cursor skipped late match: %+v %v", second, err)
	}
	frequent, err := s.List(ctx, c.Filter{Kind: "course", Query: "filler", Limit: 20})
	if err != nil || len(frequent.Items) != 20 || frequent.Items[0].ID != "prefix-019" || frequent.Next != "prefix-038" {
		t.Fatalf("prefix changed ordering: %+v %v", frequent, err)
	}
}

func assertCatalogProblem(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var failure map[string]any
	id := w.Header().Get("X-Request-ID")
	if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil || w.Code != status || len(failure) != 5 ||
		failure["code"] != code || failure["status"] != float64(status) || failure["type"] != "about:blank" ||
		failure["title"] != http.StatusText(status) || id == "" || failure["request_id"] != id ||
		w.Header().Get("Content-Type") != "application/problem+json" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("ETag") != "" {
		t.Fatalf("unexpected error fields or disclosed data, status %d, code %s", w.Code, code)
	}
}
