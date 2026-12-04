package catalog_test

import (
	"errors"
	"fmt"
	"testing"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres"
)

func TestGuardCatalogCursorsBoundDepthAndReadScope(t *testing.T) {
	service, admin, input := fixture(t)
	repo := service.Repo.(*postgres.Repository)
	if _, err := repo.DB.ExecContext(t.Context(), `UPDATE catalog.list_cursor_key SET key=key WHERE false`); err == nil {
		t.Fatal("catalog runtime role can update list cursor key")
	}
	for i := range 102 {
		id := fmt.Sprintf("bounded-%03d", i)
		input.Objects = append(input.Objects, c.Object{ID: id, Kind: "course", SchoolID: "school", Name: id, DepartmentID: "dept"})
	}
	if _, err := service.Import(t.Context(), admin, "guard-page-seed", input); err != nil {
		t.Fatal(err)
	}
	service.DirectoryMetrics = uiMetrics{}
	reader := c.Principal{Subject: "issuer:student"}
	other := c.Principal{Subject: "issuer:teacher"}
	list := func(p c.Principal, after, query string) (string, string, error) {
		out, err := service.ReadList(t.Context(), p, c.Filter{Kind: "course", Query: query, Limit: 1, After: after})
		if err != nil || len(out.Items) == 0 {
			return out.Next, "", err
		}
		return out.Next, out.Items[0].ID, err
	}
	directory := func(p c.Principal, after, query string) (string, string, error) {
		out, err := service.ReadDirectory(t.Context(), p, c.DirectoryQuery{Filter: c.Filter{Kind: "course", Query: query, Limit: 1, After: after}, Sort: "name"})
		if err != nil || len(out.Items) == 0 {
			return out.Next, "", err
		}
		return out.Next, out.Items[0].Object.ID, err
	}
	for route, read := range map[string]func(c.Principal, string, string) (string, string, error){"objects": list, "directory": directory} {
		t.Run(route, func(t *testing.T) {
			first, firstID, err := read(reader, "", "bounded-")
			if err != nil || first == "" || first == firstID || firstID != "bounded-000" {
				t.Fatalf("first page id = %q, nonempty cursor = %v, err = %v", firstID, first != "", err)
			}
			for name, check := range map[string]struct {
				p     c.Principal
				after string
				query string
			}{
				"raw ID":        {reader, firstID, "bounded-"},
				"modified":      {reader, "!" + first, "bounded-"},
				"other account": {other, first, "bounded-"},
				"other filter":  {reader, first, "different"},
			} {
				if _, _, err := read(check.p, check.after, check.query); !errors.Is(err, c.ErrInput) {
					t.Errorf("%s cursor = %v, want invalid input", name, err)
				}
			}
			next := first
			for i := 1; i < 100; i++ {
				var item string
				next, item, err = read(reader, next, "bounded-")
				if err != nil || item != fmt.Sprintf("bounded-%03d", i) || (next == "") != (i == 99) {
					t.Fatalf("page %d id = %q, nonempty cursor = %v, err = %v", i+1, item, next != "", err)
				}
			}
		})
	}
}
