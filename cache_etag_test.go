package catalog_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/httpapi"
)

func TestCatalogFilterOptionsL3CacheAndConditionalETag304(t *testing.T) {
	repo, _ := database(t)
	repo.RequireTeacherDirectory = true
	access := &readAccess{}
	svc := &c.Service{Repo: repo, ReadAccess: access}
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	importer := c.Principal{Subject: "issuer:importer", Schools: []string{"school"}, CanImport: true}
	if _, err := svc.Import(ctx, importer, "seed-l3", c.Import{
		SchoolID:  "school",
		SourceID:  "fixture",
		Revision:  1,
		FetchedAt: now,
		Objects: []c.Object{
			{ID: "school", Kind: "school", SchoolID: "school", Name: "School L3"},
			{ID: "dept-l3", Kind: "department", SchoolID: "school", Name: "Dept L3"},
			{ID: "cat-l3", Kind: "category", SchoolID: "school", Name: "Cat L3"},
			{ID: "course-l3", Kind: "course", SchoolID: "school", Name: "Course L3", DepartmentID: "dept-l3", CategoryID: "cat-l3"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	reader := c.Principal{Subject: "issuer:student", Schools: []string{"school"}}
	handler := httpapi.Handler{Service: svc, Authenticate: func(*http.Request) (c.Principal, error) { return reader, nil }}.Routes()

	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/filter-options?kind=course&school_id=school", nil)
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first filter-options status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	etag1 := rec1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("missing ETag header on filter-options response")
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("Cache-Control=%q, want private, no-cache", cc)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/filter-options?kind=course&school_id=school", nil)
	req2.Header.Set("If-None-Match", etag1)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("conditional filter-options status=%d, want 304", rec2.Code)
	}

	// Real-time authorization must run before conditional 304 short-circuit.
	access.revoked = true
	reqRevoked := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/filter-options?kind=course&school_id=school", nil)
	reqRevoked.Header.Set("If-None-Match", etag1)
	recRevoked := httptest.NewRecorder()
	handler.ServeHTTP(recRevoked, reqRevoked)
	if recRevoked.Code != http.StatusForbidden {
		t.Fatalf("revoked conditional filter-options status=%d, want 403", recRevoked.Code)
	}
	access.revoked = false

	// Mutate catalog data so directory_revision advances and verify the ETag invalidates.
	if _, err := svc.Import(ctx, importer, "seed-l3-v2", c.Import{
		SchoolID:  "school",
		SourceID:  "fixture",
		Revision:  2,
		FetchedAt: now.Add(time.Minute),
		Objects: []c.Object{
			{ID: "course-l3-2", Kind: "course", SchoolID: "school", Name: "Course L3 2", DepartmentID: "dept-l3", CategoryID: "cat-l3"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/filter-options?kind=course&school_id=school", nil)
	req3.Header.Set("If-None-Match", etag1)
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("post-mutation filter-options status=%d, want 200", rec3.Code)
	}
	if etag3 := rec3.Header().Get("ETag"); etag3 == "" || etag3 == etag1 {
		t.Fatalf("expected updated ETag after mutation, got %q (old %q)", etag3, etag1)
	}
}
