package publicids

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const IssuedReferencePrefix = "cat-ref-v1:"

// IssuedReferences is Catalog's persistent mapping for imports whose identifiers
// don't have the fixed-width format of a managed source or projection. The
// forward lookup returns public school codes mapped to themselves.
type IssuedReferences interface {
	PublicReferences(context.Context, []string) (map[string]string, error)
	InternalReferences(context.Context, []string) (map[string]string, error)
}

func (c *Codec) WithIssuedReferences(store IssuedReferences) *Codec {
	mounted := *c
	mounted.issued = store
	return &mounted
}

var (
	issuedFormat      = regexp.MustCompile(`^cat-ref-v1:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	validSource       = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	errReferenceStore = errors.New("catalog public references unavailable")
)

type referenceTransform func(string) (string, error)

// An activity key or a typed export reference may enclose a Catalog ID.
func referencePart(value string) (string, func(string) string) {
	if raw, ok := strings.CutPrefix(value, "catalog:"); ok {
		return raw, func(id string) string { return "catalog:" + id }
	}
	if activity, ok := activityIdentifier(value); ok {
		return activity.target, activity.wrap
	}
	return value, func(id string) string { return id }
}

func (c *Codec) issuedTransform(ctx context.Context, values []string, incoming bool) (referenceTransform, error) {
	unchanged := func(value string) (string, error) { return value, nil }
	if c.issued == nil || len(values) == 0 {
		return unchanged, nil
	}
	raw, external := map[string]bool{}, map[string]bool{}
	for _, value := range values {
		id, _ := referencePart(value)
		if incoming && strings.HasPrefix(id, IssuedReferencePrefix) {
			if !issuedFormat.MatchString(id) {
				return nil, errPublicReference
			}
			external[id] = true
			continue
		}
		if _, _, known := sourceIdentifier(id); !known && validSource.MatchString(id) {
			raw[id] = true
		}
	}
	if !incoming && len(raw) == 0 && len(external) == 0 {
		return unchanged, nil
	}
	forward, err := c.issued.PublicReferences(ctx, distinctIDs(raw))
	if err != nil {
		return nil, errReferenceStore
	}
	var reverse map[string]string
	if incoming && len(external) > 0 {
		reverse, err = c.issued.InternalReferences(ctx, distinctIDs(external))
		if err != nil {
			return nil, errReferenceStore
		}
	}
	return func(value string) (string, error) {
		id, wrap := referencePart(value)
		if incoming {
			if id == "" {
				return value, nil
			}
			if external[id] {
				if decoded := reverse[id]; decoded != "" {
					return wrap(decoded), nil
				}
				return "", errPublicReference
			}
			if strings.HasPrefix(id, publicPrefix) || forward[id] == id {
				return value, nil
			}
			return "", errPublicReference
		}
		if public := forward[id]; public != "" {
			return wrap(public), nil
		}
		return value, nil
	}, nil
}

func distinctIDs(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for item := range set {
		out = append(out, item)
	}
	slices.Sort(out)
	return out
}

func catalogKind(kind string) bool {
	switch kind {
	case "course", "teacher", "department", "category", "nature", "term", "term_course", "class", "assignment", "schedule":
		return true
	}
	return false
}

func explicitCatalogField(field string) bool {
	switch field {
	case "course_id", "course_ids", "teacher_id", "teacher_ids", "term_id", "term_ids", "department_id", "department_ids", "nature_id", "nature_ids", "term_course_id", "term_course_ids", "class_id", "class_ids", "schedule_id", "schedule_ids", "assignment_id", "assignment_ids", "canonical_id", "latest_term_id", "candidate_teacher_ids", "matched_department_id", "auto_teacher_id", "project_course_id", "sports_course_id":
		return true
	}
	return false
}

func catalogReferenceField(scope, field, container string, record map[string]any) bool {
	if explicitCatalogField(field) {
		return true
	}
	section, _, _ := strings.Cut(strings.TrimPrefix(scope, "/api/v1/"), "/")
	kind, _ := record["kind"].(string)
	source, _ := record["source"].(string)
	// Resource categories have their own namespace. Only the academic
	// directory uses catalog category references.
	switch field {
	case "category_id", "category_ids":
		return section == "catalog"
	case "offering_id":
		return section == "resources"
	case "target_ids":
		return section == "favorites" && catalogKind(kind)
	case "target_id":
		return section == "reviews" || source == "catalog" || section == "open-platform" && strings.HasSuffix(scope, "/public_reviews") ||
			(section == "favorites" || section == "search") && catalogKind(kind) ||
			section == "catalog" && (strings.HasSuffix(scope, "/merge") || strings.HasSuffix(scope, "/merge-preview") || container == "mappings")
	}
	if field == "source_id" && section == "catalog" && container == "mappings" {
		return true
	}
	if field == "value" && section == "information-query" {
		name, _ := record["name"].(string)
		category, _ := record["category"].(string)
		return category == "business" && explicitCatalogField(name)
	}
	if field == "ids" || field == "missing_ids" {
		return strings.HasSuffix(scope, "/references") || strings.HasSuffix(scope, "/objects/lookup") ||
			strings.HasSuffix(scope, "/resolution") || strings.HasPrefix(scope, "/api/v1/catalog/addresses/") || scope == "/api/v1/reviews/summaries"
	}
	if field != "id" {
		return false
	}
	if source == "catalog" || section == "catalog" && catalogKind(kind) {
		return true
	}
	// Composer options are catalog references consumed by the next term
	// selection, teacher lookup and review submission. Draft IDs are local to reviews.
	if scope == "/api/v1/reviews/compose" {
		return container == "terms" || container == "teachers"
	}
	if section != "catalog" {
		return container == "target" && catalogKind(kind) && (section == "search" || section == "favorites") ||
			strings.HasSuffix(scope, "/me/references") && catalogKind(kind) ||
			section == "open-platform" && (strings.HasSuffix(scope, "/catalog") && catalogKind(kind) || container == "meetings" && strings.HasSuffix(scope, "/schedule"))
	}
	switch container {
	case "departments", "categories", "natures", "terms", "department_facets", "category_facets", "nature_facets", "course", "teacher", "courses", "teachers", "offerings", "classes", "assignments", "meetings", "schedules":
		return true
	}
	return false
}

func typedCatalogPathPart(parts []string, pos int) bool {
	if len(parts) < 5 || parts[1] != "api" || parts[2] != "v1" {
		return false
	}
	switch parts[3] {
	case "catalog":
		if pos == 5 && parts[4] == "objects" && parts[5] != "lookup" {
			return true
		}
		if pos == 6 && len(parts) > 6 && ((parts[4] == "admin" && parts[5] == "objects" && parts[6] != "lookup") || parts[4] == "me" && parts[5] == "recent-courses") {
			return true
		}
		return pos == 8 && len(parts) > 8 && parts[4] == "admin" && parts[5] == "schools" && parts[7] == "terms" ||
			pos == 9 && len(parts) > 9 && parts[4] == "admin" && parts[7] == "teacher-sites" && parts[8] == "teachers"
	case "reviews":
		return pos == 5 && parts[4] == "courses"
	}
	return false
}

func pathReferences(target *url.URL, transform referenceTransform) error {
	escaped := strings.Split(target.EscapedPath(), "/")
	parts := make([]string, len(escaped))
	for index, segment := range escaped {
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			return errPublicReference
		}
		parts[index] = decoded
	}
	changed := false
	for index, raw := range parts {
		if !typedCatalogPathPart(parts, index) {
			continue
		}
		mapped, err := transform(raw)
		if err != nil {
			return err
		}
		if mapped != raw {
			escaped[index] = url.PathEscape(mapped)
			changed = true
		}
	}
	if changed {
		target.RawPath = strings.Join(escaped, "/")
		target.Path, _ = url.PathUnescape(target.RawPath)
	}
	return nil
}

func queryReferences(scope string, query url.Values, transform referenceTransform) error {
	record := map[string]any{"kind": query.Get("kind"), "source": query.Get("source")}
	for field, values := range query {
		catalogQueryID := field == "id" && strings.HasPrefix(scope, "/api/v1/open-platform/") && strings.HasSuffix(scope, "/catalog")
		if !catalogQueryID && !catalogReferenceField(scope, field, "", record) {
			continue
		}
		for i, value := range values {
			var mapped string
			var err error
			if field == "target_ids" && scope == "/api/v1/favorites/items" {
				mapped, err = transform(value)
			} else {
				mapped, err = mapList(value, transform)
			}
			if err != nil {
				return err
			}
			values[i] = mapped
		}
	}
	return nil
}

func (c *Codec) requestIssued(ctx context.Context, target *url.URL, query url.Values) error {
	if c.issued == nil {
		return nil
	}
	var references []string
	collect := func(value string) (string, error) {
		references = append(references, value)
		return value, nil
	}
	if err := pathReferences(target, collect); err != nil {
		return err
	}
	if err := queryReferences(target.Path, query, collect); err != nil {
		return err
	}
	translate, err := c.issuedTransform(ctx, references, true)
	if err != nil {
		return err
	}
	if err := queryReferences(target.Path, query, translate); err != nil {
		return err
	}
	return pathReferences(target, translate)
}

func (c *Codec) jsonIssued(ctx context.Context, scope string, data any, incoming bool) (any, bool, error) {
	if c.issued == nil {
		return data, false, nil
	}
	var references []string
	collect := func(value string) (string, error) {
		references = append(references, value)
		return value, nil
	}
	_, _ = walkIssuedJSON(scope, "", "", nil, data, collect, incoming)
	translate, err := c.issuedTransform(ctx, references, incoming)
	if err != nil {
		return nil, false, err
	}
	changed := false
	tracked := func(value string) (string, error) {
		out, err := translate(value)
		if err == nil && out != value {
			changed = true
		}
		return out, err
	}
	mapped, err := walkIssuedJSON(scope, "", "", nil, data, tracked, incoming)
	return mapped, changed, err
}

func walkIssuedJSON(scope, field, container string, record map[string]any, value any, transform referenceTransform, incoming bool) (any, error) {
	switch value := value.(type) {
	case string:
		if catalogReferenceField(scope, field, container, record) {
			return transform(value)
		}
		if !incoming && (field == "avatar_url" || field == "photo_url" || field == "href" || field == "target_path" || field == "url") {
			return mapIssuedLink(value, transform)
		}
	case []any:
		for i, child := range value {
			mapped, err := walkIssuedJSON(scope, field, container, record, child, transform, incoming)
			if err != nil {
				return nil, err
			}
			value[i] = mapped
		}
	case map[string]any:
		for key, child := range value {
			mapped, err := walkIssuedJSON(scope, key, field, value, child, transform, incoming)
			if err != nil {
				return nil, err
			}
			value[key] = mapped
		}
	}
	return value, nil
}

func mapIssuedLink(value string, transform referenceTransform) (string, error) {
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") {
		return value, nil
	}
	target, err := url.Parse(value)
	if err != nil {
		return value, nil
	}
	oldPath := target.Path
	query := target.Query()
	originalQuery := query.Encode()
	if err := queryReferences(oldPath, query, transform); err != nil {
		return "", err
	}
	if err := pathReferences(target, transform); err != nil {
		return "", err
	}
	if target.Path != oldPath || query.Encode() != originalQuery {
		target.RawQuery = query.Encode()
		return target.String(), nil
	}
	return value, nil
}
