package catalog

import (
	"regexp"
	"slices"
	"strings"
)

const homepageContactMarker = "\uE000"

func stripHomepageContactMarker(value string) string {
	return strings.ReplaceAll(value, homepageContactMarker, "")
}

// Include all contact aliases when masking the default view. The rules for
// suppressing unlisted source copies are evaluated earlier in the renderer.
func maskedContactLabel(label string) bool {
	switch teacherHomepageAliases[label] {
	case "email", "phone", "office_location":
		return true
	}
	return contactLabel(label)
}

// The default projection masks contacts using the already-authorized fields.
// The same presentation without these markers serves the explicit reveal.
func maskHomepageContacts(profile *TeacherHomepage) bool {
	if profile == nil {
		return false
	}
	phones := make(map[string]bool)
	for _, phone := range homepagePhone.FindAllString(profile.Phone, -1) {
		if digits := homepageDigits(phone); len(digits) >= 7 {
			phones[digits] = true
		}
	}
	office := homepageOfficeCopies(profile.OfficeLocation)
	masked := false
	mask := func(value string) string {
		result := homepageEmail.ReplaceAllString(value, homepageContactMarker)
		if office != nil {
			result = office.ReplaceAllString(result, homepageContactMarker)
		}
		if len(phones) > 0 {
			result = homepagePhone.ReplaceAllStringFunc(result, func(candidate string) string {
				if phones[homepageDigits(candidate)] {
					return homepageContactMarker
				}
				return candidate
			})
		}
		if result != value {
			masked = true
		}
		lines := strings.Split(result, "\n")
		for i, line := range lines {
			label := homepageLabelPrefix.FindStringSubmatch(line)
			if label != nil && maskedContactLabel(teacherHomepageLabelKey(label[1])) && strings.TrimSpace(line[len(label[0]):]) != "" {
				lines[i] = label[0] + homepageContactMarker
				masked = true
			}
		}
		return strings.Join(lines, "\n")
	}
	for _, field := range teacherHomepageScalarFields {
		s := homepageScalar(profile, field)
		if field == "email" || field == "phone" || field == "office_location" {
			if *s != "" {
				masked = true
				*s = homepageContactMarker
			}
		} else {
			*s = mask(*s)
		}
	}
	for i := range profile.Fields {
		f := &profile.Fields[i]
		if maskedContactLabel(teacherHomepageLabelKey(f.Label)) {
			masked = true
			f.Value = homepageContactMarker
		} else {
			f.Value = mask(f.Value)
		}
		f.Label = mask(f.Label)
	}
	for i := range profile.Sections {
		s := &profile.Sections[i]
		if maskedContactLabel(teacherHomepageLabelKey(s.Title)) {
			masked = true
			s.Text = homepageContactMarker
		} else {
			s.Text = mask(s.Text)
		}
		s.Title = mask(s.Title)
	}
	return masked
}

func homepageOfficeCopies(value string) *regexp.Regexp {
	var alternatives []string
	for line := range strings.SplitSeq(value, "\n") {
		key := teacherHomepageLabelKey(line)
		// A bare room number or date can also occur in academic text.
		if key == "" || homepageNumericValue.MatchString(key) {
			continue
		}
		parts := strings.Fields(line)
		for i, part := range parts {
			parts[i] = regexp.QuoteMeta(part)
		}
		alternatives = append(alternatives, strings.Join(parts, `[\t \p{Zs}]+`))
	}
	if len(alternatives) == 0 {
		return nil
	}
	slices.SortFunc(alternatives, func(a, b string) int { return len(b) - len(a) })
	return regexp.MustCompile("(?i:" + strings.Join(alternatives, "|") + ")")
}
