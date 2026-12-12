package catalog_test

import (
	"encoding/json"
	"errors"
	"fmt"
	c "github.com/StuHelper/stuhelper-catalog"
	"testing"
)

func TestEncodedPaginationIndependentReaders(t *testing.T) {
	s, admin, input := fixture(t)
	for i := range 4 {
		id := fmt.Sprintf("sample-%03d", i)
		input.Objects = append(input.Objects, c.Object{ID: id, Kind: "course", SchoolID: "school", Name: id, DepartmentID: "dept"})
	}
	if _, err := s.Import(t.Context(), admin, "sample-paging", input); err != nil {
		t.Fatal(err)
	}
	s.DirectoryMetrics = uiMetrics{}
	for _, dir := range []bool{false, true} {
		read := func(who, after string) (string, error) {
			p := c.Principal{Subject: "issuer:" + who}
			f := c.Filter{Kind: "course", Limit: 1, Query: "sample-", After: after}
			var page struct{ Next string }
			var raw []byte
			if dir {
				v, e := s.ReadDirectoryEncoded(t.Context(), p, c.DirectoryQuery{Filter: f, Sort: "name"})
				if e != nil {
					return "", e
				}
				raw = v.RawJSON
			} else {
				v, e := s.ReadListEncoded(t.Context(), p, f)
				if e != nil {
					return "", e
				}
				raw = v.RawJSON
			}
			e := json.Unmarshal(raw, &page)
			return page.Next, e
		}
		a, e := read("student", "")
		if a == "" || e != nil {
			t.Fatal(e)
		}
		b, e := read("teacher", "")
		if b == "" || e != nil {
			t.Fatal(e)
		}
		_, eb := read("teacher", b)
		_, ea := read("student", a)
		t.Logf("directory=%v same=%v second-reader-next=%v invalid-input=%v first-reader-next=%v", dir, a == b, eb, errors.Is(eb, c.ErrInput), ea)
		if a == b || ea != nil || eb != nil {
			t.Error("expected both readers to page")
		}
	}
}
