package catalog_test

import (
	"encoding/json"
	"os"

	"testing"
)

func TestGuardReadContract(t *testing.T) {
	want := map[string]string{
		"/api/v1/catalog/objects":                                                   "catalog.list",
		"/api/v1/catalog/directory":                                                 "catalog.list",
		"/api/v1/catalog/filter-options":                                            "catalog.list",
		"/api/v1/catalog/objects/{id}":                                              "catalog.detail",
		"/api/v1/catalog/objects/lookup":                                            "catalog.detail",
		"/api/v1/catalog/objects/{id}/summary":                                      "catalog.detail",
		"/api/v1/catalog/addresses/{kind}/{address}":                                "catalog.detail",
		"/api/v1/catalog/objects/{id}/resolution":                                   "catalog.detail",
		"/api/v1/catalog/objects/{id}/teacher-homepage/photos/{photo_id}/thumbnail": "teacher.detail",
		"/api/v1/catalog/objects/{id}/teacher-homepage/photos/{photo_id}":           "teacher.detail",
		"/api/v1/catalog/objects/{id}/teacher-homepage/media":                       "teacher.detail",
		"/api/v1/catalog/objects/{id}/teacher-homepage/images/{image_id}":           "teacher.detail",
		"/api/v1/catalog/objects/{id}/teacher-homepage":                             "teacher.detail",
	}
	var contract struct {
		Paths map[string]map[string]json.RawMessage
	}
	raw, err := os.ReadFile("contracts/catalog.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	for path, operations := range contract.Paths {
		for _, method := range []string{"get", "head"} {
			operation, exists := operations[method]
			if !exists {
				continue
			}
			var read struct {
				Category string `json:"x-stuhelper-guard-category"`
				Object   string `json:"x-stuhelper-guard-object"`
				Variant  struct {
					In        string `json:"in"`
					Parameter string `json:"parameter"`
					Value     string `json:"value"`
					Category  string `json:"category"`
				} `json:"x-stuhelper-guard-variant"`
			}
			if err := json.Unmarshal(operation, &read); err != nil {
				t.Fatal(err)
			}
			object := ""
			switch path {
			case "/api/v1/catalog/objects/{id}", "/api/v1/catalog/objects/{id}/summary", "/api/v1/catalog/objects/{id}/teacher-homepage":
				if method == "get" {
					object = "id"
				}
			}
			if read.Object != object {
				t.Errorf("%s %s Guard coverage object = %q, want %q", method, path, read.Object, object)
			}
			variantSource, variantCategory := "", ""
			switch path {
			case "/api/v1/catalog/objects", "/api/v1/catalog/directory", "/api/v1/catalog/filter-options":
				variantSource, variantCategory = "query", "teacher.list"
			case "/api/v1/catalog/addresses/{kind}/{address}":
				variantSource, variantCategory = "path", "teacher.detail"
			}
			if read.Variant.In != variantSource || read.Variant.Category != variantCategory ||
				variantCategory != "" && (read.Variant.Parameter != "kind" || read.Variant.Value != "teacher") {
				t.Errorf("%s %s Guard variant = %+v, want %s/%s", method, path, read.Variant, variantSource, variantCategory)
			}
			if read.Category != want[path] {
				t.Errorf("%s %s category = %q, want %q", method, path, read.Category, want[path])
			}
		}
	}
	for path := range want {
		if _, exists := contract.Paths[path]["get"]; !exists {
			t.Errorf("missing guarded GET operation %s", path)
		}
	}
}
