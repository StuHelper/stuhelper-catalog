package catalog_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/httpapi"
	"github.com/StuHelper/stuhelper-catalog/publicids"
	"github.com/StuHelper/stuhelper-platform/transport"
)

func TestCatalogAdminConditionalReadsRecheckPermission(t *testing.T) {
	svc, admin, input := fixture(t)
	if _, err := svc.Import(t.Context(), admin, "admin-cache", input); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutTimetable(t.Context(), admin, timetable()); err != nil {
		t.Fatal(err)
	}
	course, err := svc.AdminRead(t.Context(), admin, "course")
	if err != nil {
		t.Fatal(err)
	}
	svc.TeacherRefreshScheduleSchools = []string{"school"}
	admin.CanReadTeacherSites = true
	admin.CanManageTeacherRefreshSchedule = true
	viewer := admin
	h := httpapi.Handler{Service: svc, Authenticate: func(*http.Request) (c.Principal, error) { return viewer, nil }}.Routes()
	const (
		objects = "/api/v1/catalog/admin/objects"
		detail  = objects + "/course"
		school  = "/api/v1/catalog/admin/schools/school"
		sites   = school + "/teacher-sites"
	)
	for _, path := range []string{
		"/api/v1/catalog/addresses/course/" + course.AddressID, "/api/v1/catalog/objects/course/resolution",
		objects + "?kind=course&school_id=school", objects + "/lookup?ids=course",
		detail + "/summary", detail + "/resolution", detail,
		school + "/terms/term1/timetable", school + "/directory-projection",
		sites + "/refresh", sites + "/refresh-schedule", sites + "/unmatched",
		sites + "/review/sites", sites + "/review/teachers", sites + "/homepage-counts", sites + "/allowlist",
	} {
		t.Run(path, func(t *testing.T) {
			viewer = admin
			if !strings.HasPrefix(path, "/api/v1/catalog/admin/") {
				viewer = c.Principal{Subject: "issuer:student"}
			}
			read := func(tag string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				if tag != "" {
					req.Header.Set("If-None-Match", tag)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				return w
			}
			first := read("")
			tag := first.Header().Get("ETag")
			if first.Code != 200 || !strings.HasPrefix(tag, `"`) || first.Header().Get("Cache-Control") != "private, no-cache" {
				t.Fatalf("initial: %d %v", first.Code, first.Header())
			}
			if hit := read(tag); hit.Code != 304 || hit.Body.Len() != 0 || hit.Header().Get("ETag") != tag {
				t.Fatalf("hit: %d %v %s", hit.Code, hit.Header(), hit.Body)
			}
			viewer = admin
			viewer.Schools = []string{"other"}
			denied := read(tag)
			if denied.Code != 403 || denied.Header().Get("ETag") != "" || denied.Header().Get("Cache-Control") != "no-store" || denied.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("denied: %d %v", denied.Code, denied.Header())
			}
			if path != detail {
				return
			}
			viewer = admin
			name := "Renamed course"
			if _, err := svc.Correct(t.Context(), admin, "course", "rename-for-revalidation", c.Correction{Revision: 1, Name: &name}); err != nil {
				t.Fatal(err)
			}
			updated := read(tag)
			if next := updated.Header().Get("ETag"); updated.Code != 200 || next == "" || next == tag || !strings.Contains(updated.Body.String(), name) {
				t.Fatalf("updated: %d %v %s", updated.Code, updated.Header(), updated.Body)
			}
		})
	}
}

func TestCatalogHTTPProblemsAndPublicIDFailures(t *testing.T) {
	codec, err := publicids.New(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := codec.Middleware(httpapi.Handler{Authenticate: func(*http.Request) (c.Principal, error) { return c.Principal{}, nil }}.Routes())
	for _, tc := range []struct {
		path, code string
		status     int
	}{
		{"/api/v1/catalog/objects", "unauthenticated", 401},
		{"/api/v1/catalog/objects?q=%ZZ", "invalid_input", 400},
		{"/api/v1/catalog/missing/route", "not_found", 404},
		{"/api/v1/catalog/imports", "method_not_allowed", 405},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("If-None-Match", "*")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if tc.status == 405 && w.Header().Get("Allow") != http.MethodPost {
			t.Errorf("Allow: %q", w.Header().Get("Allow"))
		}
		var p transport.ProblemDetails
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil ||
			w.Code != tc.status || p.Status != tc.status || p.Code != tc.code || p.Type == "" || p.Title == "" ||
			p.RequestID == "" || p.RequestID != w.Header().Get("X-Request-ID") ||
			w.Header().Get("Content-Type") != "application/problem+json" ||
			w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("ETag") != "" {
			t.Errorf("%s: %v %d %v %s", tc.path, err, w.Code, w.Header(), w.Body)
		}
	}
}
