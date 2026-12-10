package catalog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/httpapi"
	"github.com/StuHelper/stuhelper-catalog/postgres"
	"github.com/StuHelper/stuhelper-catalog/publicids"
)

func TestIssuedCatalogReferencesProtectManualImportsAndExistingObjects(t *testing.T) {
	ctx := t.Context()
	repo, migration := database(t)
	service := &c.Service{Repo: repo, ReadAccess: &readAccess{}}
	admin := c.Principal{Subject: "issuer:source-operator", Schools: []string{"school"}, CanImport: true}
	reader := c.Principal{Subject: "issuer:student"}
	if _, err := migration.Exec(context.Background(), `DROP TRIGGER IF EXISTS issue_public_object_reference ON catalog.objects; ALTER TABLE catalog.objects DROP COLUMN IF EXISTS public_reference; DROP TABLE catalog.goose_db_version, catalog.schema_migration_checksums`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Import(ctx, admin, "original-import", c.Import{SchoolID: "school", SourceID: "manual-sheet", Revision: 1, FetchedAt: time.Now(), Objects: []c.Object{
		{ID: "school", SchoolID: "school", Kind: "school", Name: "Test School"},
		{ID: "department-1", SchoolID: "school", Kind: "department", Name: "Test Department"},
		{ID: "course-1", SchoolID: "school", Kind: "course", Name: "Older Course", Code: "CS101", DepartmentID: "department-1"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(ctx, migration); err != nil {
		t.Fatal(err)
	}
	if err := repo.CheckIssuedReferences(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Pool.Exec(context.Background(), `UPDATE catalog.objects SET public_reference=gen_random_uuid() WHERE id='course-1'`); err == nil {
		t.Fatal("the Catalog runtime role may overwrite public IDs")
	}
	codec, err := publicids.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	codec = codec.WithIssuedReferences(repo)
	catalog := httpapi.Handler{Service: service, Authenticate: func(r *http.Request) (c.Principal, error) {
		if r.Method == http.MethodPost {
			return admin, nil
		}
		return reader, nil
	}}.Routes()
	modules := http.NewServeMux()
	modules.Handle("/api/v1/catalog/", catalog)
	modules.HandleFunc("GET /api/v1/resources", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("course_id") != "course-1" {
			t.Errorf("resource provider received %q", r.URL.Query().Get("course_id"))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{
			"id": "course-1", "title": "course-1", "associations": map[string]any{"course_id": "course-1"},
		}}})
	})
	handler := codec.Middleware(modules)
	request := func(method, path, payload string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(payload))
		if payload != "" {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Idempotency-Key", "manual-import-2")
		}
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, r)
		if reply.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, reply.Code, status, reply.Body.String())
		}
		return reply
	}
	in := c.Import{SchoolID: "school", SourceID: "manual-sheet", Revision: 2, FetchedAt: time.Now(), Objects: []c.Object{
		{ID: "course-2", SchoolID: "school", Kind: "course", Name: "Newer Course", Code: "CS102", DepartmentID: "department-1"},
		{ID: "buaa:course:6dd09ca78fd4affd9b9357dd36d28d40", SchoolID: "school", Kind: "course", Name: "Managed Course", Code: "CS103"},
	}}
	payload, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	request(http.MethodPost, "/api/v1/catalog/imports", string(payload), http.StatusOK)
	out := request(http.MethodGet, "/api/v1/catalog/objects?kind=course", "", http.StatusOK)
	var page c.Page
	if err := json.Unmarshal(out.Body.Bytes(), &page); err != nil || len(page.Items) != 3 {
		t.Fatalf("course list = %+v, %v", page, err)
	}
	objects := make(map[string]c.Object)
	for _, item := range page.Items {
		objects[item.Code] = item
	}
	older, newer := objects["CS101"], objects["CS102"]
	pattern := regexp.MustCompile(`^cat-ref-v1:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !pattern.MatchString(older.ID) || !pattern.MatchString(newer.ID) || older.ID == newer.ID || !pattern.MatchString(older.DepartmentID) || older.DepartmentID != newer.DepartmentID || !strings.HasPrefix(objects["CS103"].ID, "cat-v1:") {
		t.Fatalf("published references did not separate business codes from IDs: %+v", objects)
	}
	request(http.MethodGet, "/api/v1/catalog/objects/course-1", "", http.StatusBadRequest)
	request(http.MethodGet, "/api/v1/catalog/objects/course-2", "", http.StatusBadRequest)
	request(http.MethodGet, "/api/v1/catalog/objects/unknown-source-reference", "", http.StatusBadRequest)
	request(http.MethodGet, "/api/v1/catalog/objects/school", "", http.StatusOK)
	request(http.MethodGet, "/api/v1/catalog/o%62jects/course-1", "", http.StatusBadRequest)
	request(http.MethodGet, "/api/v1/catalog/objects/lookup?ids=course-1", "", http.StatusBadRequest)
	request(http.MethodGet, "/api/v1/resources?course_id=course-1", "", http.StatusBadRequest)
	request(http.MethodGet, "/api/v1/resources?course_id=unknown-source-reference", "", http.StatusBadRequest)
	detail := request(http.MethodGet, "/api/v1/catalog/objects/"+url.PathEscape(older.ID), "", http.StatusOK)
	var object c.Object
	if err := json.Unmarshal(detail.Body.Bytes(), &object); err != nil || object.ID != older.ID || object.Code != "CS101" {
		t.Fatalf("resolved detail = %+v, %v", object, err)
	}
	cross := request(http.MethodGet, "/api/v1/resources?course_id="+url.QueryEscape(older.ID), "", http.StatusOK).Body.String()
	if !strings.Contains(cross, `"id":"course-1"`) || !strings.Contains(cross, `"title":"course-1"`) || !strings.Contains(cross, `"course_id":"`+older.ID+`"`) {
		t.Fatalf("typed association and independent resource record disagree: %s", cross)
	}
	if err := postgres.Migrate(ctx, migration); err != nil {
		t.Fatal(err)
	}
	repeat := request(http.MethodGet, "/api/v1/catalog/objects/"+url.PathEscape(older.ID), "", http.StatusOK)
	if err := json.Unmarshal(repeat.Body.Bytes(), &object); err != nil || object.ID != older.ID {
		t.Fatalf("re-running migration changed the issued ID: %+v, %v", object, err)
	}
}
