package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func normalizedNames(values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = c.PolicyName(v)
	}
	return out
}

func (t *transaction) applyDisplayPolicy(school string, report *c.ProjectionReport) error {
	version, p := report.Version, report.Policy
	if len(p.ExcludedCourseNames)+len(p.ExcludedCategoryNames) > 0 {
		excluded, err := t.q.DeleteExcludedProjectionCourses(t.ctx, db.DeleteExcludedProjectionCoursesParams{
			Version: version,
			Column2: normalizedNames(p.ExcludedCourseNames),
			Column3: normalizedNames(p.ExcludedCategoryNames),
		})
		if err != nil {
			return safe(err)
		}
		report.ExcludedCourses = excluded
	}
	if len(p.CategoryAliases) > 0 || p.Sports != nil {
		if err := t.applyCategoryAliases(school, report); err != nil {
			return err
		}
	}
	if p.Sports == nil {
		return nil
	}
	return t.buildSportsProjects(school, report)
}

func (t *transaction) ensureDisplayCategory(school, name string, report *c.ProjectionReport, categories map[string]c.Object) (c.Object, error) {
	if object, ok := categories[c.PolicyName(name)]; ok {
		return object, nil
	}
	sum := sha256.Sum256([]byte(school + "\x00" + c.PolicyName(name)))
	object := c.Object{ID: "display:category:" + hex.EncodeToString(sum[:16]), Kind: "category", SchoolID: school, Name: name, Aliases: []string{}, Revision: report.Version, UpdatedAt: report.BuiltAt}
	raw, err := encodeJSON(object)
	if err != nil {
		return object, err
	}
	if err = t.q.InsertProjectionCategoryObject(t.ctx, db.InsertProjectionCategoryObjectParams{
		Version:  report.Version,
		ID:       object.ID,
		SchoolID: school,
		Name:     name,
		Column5:  raw,
	}); err != nil {
		return object, safe(err)
	}
	categories[c.PolicyName(name)] = object
	return object, nil
}

func (t *transaction) applyCategoryAliases(school string, report *c.ProjectionReport) error {
	rawRows, err := t.q.ListProjectionCategories(t.ctx, report.Version)
	objects, err := decodeMany[c.Object](rawRows, err)
	if err != nil {
		return err
	}
	if len(objects) > 1000 {
		return c.ErrUnavailable
	}
	byName := map[string]c.Object{}
	for _, object := range objects {
		key := c.PolicyName(object.Name)
		if _, ok := byName[key]; !ok {
			byName[key] = object
		}
	}
	aliases := map[string]string{}
	retired := map[string]bool{}
	for _, rule := range report.Policy.CategoryAliases {
		target, err := t.ensureDisplayCategory(school, rule.To, report, byName)
		if err != nil {
			return err
		}
		for _, object := range objects {
			if (c.PolicyName(object.Name) == c.PolicyName(rule.From) || c.PolicyName(object.Name) == c.PolicyName(rule.To)) && object.ID != target.ID {
				aliases[object.ID] = target.ID
				retired[object.ID] = retired[object.ID] || rule.RetireSource
			}
		}
	}
	if report.Policy.Sports != nil {
		if _, err := t.ensureDisplayCategory(school, report.Policy.Sports.CategoryName, report, byName); err != nil {
			return err
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	// Valid policies have no chains. Remap all category IDs in one scan of
	// the candidate generation, including same-name source duplicates.
	mapping, err := encodeJSON(aliases)
	if err != nil {
		return err
	}
	if err = t.q.RemapProjectionCategories(t.ctx, db.RemapProjectionCategoriesParams{
		Version: report.Version,
		Column2: mapping,
	}); err != nil {
		return safe(err)
	}
	for from := range retired {
		if retired[from] {
			delete(aliases, from)
		}
	}
	if len(aliases) > 0 {
		mapping, err = encodeJSON(aliases)
		if err != nil {
			return err
		}
		if err = t.q.InsertProjectionAliasesFromMap(t.ctx, db.InsertProjectionAliasesFromMapParams{
			Version: report.Version,
			Column2: mapping,
		}); err != nil {
			return safe(err)
		}
	}
	return nil
}

type sportsCode struct {
	Code string `json:"code"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (t *transaction) buildSportsProjects(school string, report *c.ProjectionReport) error {
	policy := report.Policy.Sports
	codes := []sportsCode{}
	for _, project := range policy.Projects {
		for _, code := range project.SourceCodes {
			codes = append(codes, sportsCode{code, c.SportsProjectID(school, project.Key), project.Name})
		}
	}
	sourceCategories := []string{c.PolicyName(policy.CategoryName)}
	for _, alias := range report.Policy.CategoryAliases {
		if c.PolicyName(alias.To) == c.PolicyName(policy.CategoryName) {
			sourceCategories = append(sourceCategories, c.PolicyName(alias.From))
		}
	}
	raw, err := encodeJSON(codes)
	if err != nil {
		return err
	}
	category, err := t.q.GetProjectionCategoryIDByName(t.ctx, db.GetProjectionCategoryIDByNameParams{
		Version: report.Version,
		Column2: c.PolicyName(policy.CategoryName),
	})
	if err != nil {
		return safe(err)
	}
	courseNames := normalizedNames(policy.CourseNames)
	steps := []func() error{
		func() error {
			return t.q.SportsBuildStep01(t.ctx, db.SportsBuildStep01Params{
				Version: report.Version, Column2: school, CategoryID: category, Column4: courseNames, Column5: raw, Column6: sourceCategories,
			})
		},
		func() error {
			return t.q.SportsBuildStep02(t.ctx, db.SportsBuildStep02Params{
				Version: report.Version, Column2: school, Column3: category, Column4: courseNames, Column5: raw, Column6: sourceCategories,
			})
		},
		func() error {
			return t.q.SportsBuildStep03(t.ctx, db.SportsBuildStep03Params{
				Version: report.Version, SchoolID: school, CategoryID: category, Column4: courseNames, Column5: raw, Column6: sourceCategories,
			})
		},
		func() error {
			return t.q.SportsBuildStep04(t.ctx, db.SportsBuildStep04Params{
				Version: report.Version, SchoolID: school, CategoryID: category, Column4: courseNames, Column5: raw, Column6: sourceCategories,
			})
		},
		func() error {
			return t.q.SportsBuildStep05(t.ctx, db.SportsBuildStep05Params{
				Version: report.Version, Column2: school, CategoryID: category, Column4: courseNames, Column5: raw, Column6: sourceCategories,
			})
		},
		func() error {
			return t.q.SportsBuildStep06(t.ctx, db.SportsBuildStep06Params{
				Version: report.Version, Column2: school, Column3: category, Column4: courseNames, Column5: raw, Column6: sourceCategories,
			})
		},
		func() error {
			return t.q.SportsBuildStep07(t.ctx, db.SportsBuildStep07Params{
				Version: report.Version, SchoolID: school, Column3: category, Column4: courseNames, Column5: raw, Column6: sourceCategories,
			})
		},
	}
	for index, runStep := range steps {
		started := time.Now()
		if err = runStep(); err != nil {
			slog.ErrorContext(t.ctx, "catalog sports projection failed", "step", index+1, "reason", projectionErrorCode(err))
			return safe(err)
		}
		if elapsed := time.Since(started); elapsed > 300*time.Millisecond {
			slog.InfoContext(t.ctx, "catalog sports projection stage", "step", index+1, "duration_ms", elapsed.Milliseconds())
		}
	}
	counts, err := t.q.GetSportsProjectionCounts(t.ctx, report.Version)
	if err != nil {
		return safe(err)
	}
	report.SportsSourceCourses = counts.SourceCourses
	report.SportsProjects = counts.Projects
	report.SportsClasses = counts.Classes
	report.UnresolvedSportsClasses = counts.Unresolved
	rawReasons, err := t.q.GetSportsUnresolvedReasons(t.ctx, report.Version)
	reasons, err := decodeOne[map[string]int64](rawReasons, err)
	report.SportsUnresolvedReasons = reasons
	return err
}
