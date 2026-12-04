package catalog

// TeacherRefreshDiagnostic is a maintenance receipt for a failed crawler run.
type TeacherRefreshDiagnostic struct {
	Code        string                  `json:"code"`
	Stage       string                  `json:"stage"`
	URLCategory string                  `json:"url_category"`
	Progress    *TeacherRefreshProgress `json:"progress,omitempty"`
}

// TeacherRefreshProgress is a point-in-time sample, including partial counts.
type TeacherRefreshProgress struct {
	Stage          string                        `json:"stage"`
	SitesCompleted int64                         `json:"sites_completed"`
	Requests       int64                         `json:"requests"`
	LastRequest    TeacherRefreshRequestProgress `json:"last_request,omitzero"`
}

// TeacherRefreshRequestProgress summarizes the most recently started request.
// For a request in flight, ElapsedMS is its age at the time of sampling.
type TeacherRefreshRequestProgress struct {
	URLCategory string `json:"url_category"`
	ElapsedMS   int64  `json:"elapsed_ms"`
	InFlight    bool   `json:"in_flight"`
}

func (p TeacherRefreshProgress) Valid() bool {
	if !validTeacherRefreshStage(p.Stage) || p.Stage == "unknown" ||
		p.SitesCompleted < 0 || p.SitesCompleted > teacherRefreshMaxSites ||
		p.Requests < 0 || p.Requests > TeacherRefreshMaxRequests {
		return false
	}
	if p.Requests == 0 {
		return p.LastRequest == (TeacherRefreshRequestProgress{})
	}
	return validTeacherRefreshURLCategory(p.LastRequest.URLCategory) && p.LastRequest.URLCategory != "none" &&
		p.LastRequest.ElapsedMS >= 0 && p.LastRequest.ElapsedMS <= teacherFullRefreshTimeout.Milliseconds()
}

func validTeacherRefreshStage(stage string) bool {
	switch stage {
	case "setup", "list", "detail", "snapshot", "unknown":
		return true
	default:
		return false
	}
}

func validTeacherRefreshURLCategory(category string) bool {
	switch category {
	case "none", "list", "homepage", "column", "public_field", "portrait", "body_image", "unknown":
		return true
	default:
		return false
	}
}

func (d TeacherRefreshDiagnostic) Valid() bool {
	if !validTeacherRefreshStage(d.Stage) || !validTeacherRefreshURLCategory(d.URLCategory) ||
		d.Progress != nil && !d.Progress.Valid() {
		return false
	}
	switch d.Code {
	case "crawler_exit", "local_io_or_lock_failed", "unexpected_crawler_error", "timeout", "worker_interrupted",
		"body_image_too_large", "body_image_type_mismatch", "duplicate_list_entries", "field_too_large",
		"homepage_access_blocked", "homepage_identity_conflict", "homepage_not_found", "homepage_service_unavailable",
		"html_nesting_limit", "html_node_limit", "http_rejected", "incomplete_tab_panels", "invalid_body_image",
		"invalid_body_image_dimensions", "invalid_body_image_file", "invalid_cached_body_image", "invalid_cached_photo",
		"invalid_homepage", "invalid_homepage_html", "invalid_image_directory", "invalid_image_url", "invalid_inline_body_image",
		"invalid_list_json", "invalid_list_name", "invalid_list_page", "invalid_list_record", "invalid_list_total",
		"invalid_offline_directory", "invalid_offline_file", "invalid_offline_image", "invalid_offline_manifest",
		"invalid_photo", "invalid_photo_dimensions", "invalid_portrait_exclusions", "invalid_public_display_field",
		"invalid_public_display_response", "invalid_redirect", "invalid_request_url", "invalid_response_encoding",
		"list_changed_during_refresh", "list_changed_or_incomplete", "nonpublic_image_dns", "photo_too_large",
		"photo_type_mismatch", "pillow_missing_or_incomplete", "private_image_source", "record_too_large",
		"request_failed", "response_too_large", "short_first_page", "snapshot_photos_too_large", "snapshot_too_large",
		"source_outside_access_window", "tab_access_blocked", "tab_service_unavailable", "too_many_body_media",
		"too_many_display_fields", "too_many_fields", "too_many_redirects", "too_many_sections", "too_many_site_pages",
		"unrecognized_homepage_body", "unrecognized_tab_body", "unsupported_tab_pagination":
		return true
	default:
		return false
	}
}
