package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/StuHelper/stuhelper-platform/policy"
)

const (
	PolicyPlatformStartTermOrderKey = "catalog.platform_start_term_order_key"
	PolicySyncIntervalSeconds       = "catalog.sync_interval_seconds"

	defaultStartTermOrderLabel = "2023-autumn"
	defaultSyncIntervalSeconds = 86400
	minStartTermPolicyYear     = 2015
	maxStartTermPolicyYear     = 2050
)

// MinPolicyStartTermOrderKey is the earliest term order key accepted by dynamic start-term policies and directory rebuilds.
func MinPolicyStartTermOrderKey() int {
	return TermOrderKey(minStartTermPolicyYear, "spring")
}

func validStartTermOrderLabels() []string {
	seasons := []string{"spring", "summer", "autumn"}
	labels := make([]string, 0, (maxStartTermPolicyYear-minStartTermPolicyYear+1)*len(seasons))
	for year := minStartTermPolicyYear; year <= maxStartTermPolicyYear; year++ {
		for _, season := range seasons {
			labels = append(labels, fmt.Sprintf("%04d-%s", year, season))
		}
	}
	return labels
}

// PolicyDescriptors returns the dynamic configuration descriptors owned by catalog.
func PolicyDescriptors() []policy.Descriptor {
	syncMin, syncMax := int64(300), int64(604800)
	return []policy.Descriptor{
		{
			Key:            PolicyPlatformStartTermOrderKey,
			Module:         "catalog",
			Scope:          policy.SchoolOverridable,
			ValueType:      policy.Enum,
			EnumValues:     validStartTermOrderLabels(),
			Default:        json.RawMessage(strconv.Quote(defaultStartTermOrderLabel)),
			TitleKey:       "policy.catalog.platform_start_term_order_key.title",
			DescriptionKey: "policy.catalog.platform_start_term_order_key.description",
		},
		{
			Key:            PolicySyncIntervalSeconds,
			Module:         "catalog",
			Scope:          policy.SchoolOverridable,
			ValueType:      policy.DurationSeconds,
			Unit:           "seconds",
			Default:        json.RawMessage(strconv.Itoa(defaultSyncIntervalSeconds)),
			Min:            &syncMin,
			Max:            &syncMax,
			TitleKey:       "policy.catalog.sync_interval_seconds.title",
			DescriptionKey: "policy.catalog.sync_interval_seconds.description",
		},
	}
}

// ParseTermOrderKeyLabel parses labels formatted as "<YYYY>-<spring|summer|autumn>".
func ParseTermOrderKeyLabel(label string) (year int, season string, orderKey int, ok bool) {
	yPart, sPart, found := strings.Cut(strings.TrimSpace(label), "-")
	if !found || len(yPart) != 4 {
		return 0, "", 0, false
	}
	year, err := strconv.Atoi(yPart)
	if err != nil {
		return 0, "", 0, false
	}
	orderKey = TermOrderKey(year, sPart)
	if orderKey == 0 {
		return 0, "", 0, false
	}
	return year, sPart, orderKey, true
}

type firstTermCutoff struct {
	year     int
	season   string
	orderKey int
}

type firstTermOrderContextKey struct{}

// WithFirstTermOrderKey propagates a resolved school start-term lower bound into repository queries.
func WithFirstTermOrderKey(ctx context.Context, orderKey int) context.Context {
	if orderKey <= 0 {
		return ctx
	}
	year, season := decodeTermOrderKey(orderKey)
	return context.WithValue(ctx, firstTermOrderContextKey{}, firstTermCutoff{year: year, season: season, orderKey: orderKey})
}

// WithFirstTermCutoff propagates a resolved school start-term cutoff (year, season, orderKey) into repository queries and projection rebuilds.
func WithFirstTermCutoff(ctx context.Context, year int, season string, orderKey int) context.Context {
	if orderKey <= 0 {
		orderKey = TermOrderKey(year, season)
	}
	if orderKey <= 0 {
		return ctx
	}
	return context.WithValue(ctx, firstTermOrderContextKey{}, firstTermCutoff{year: year, season: season, orderKey: orderKey})
}

func decodeTermOrderKey(orderKey int) (int, string) {
	year := orderKey / 10
	switch orderKey % 10 {
	case 1:
		return year, "spring"
	case 2:
		return year, "summer"
	case 3:
		return year, "autumn"
	default:
		return 0, ""
	}
}

// FirstTermCutoffFor returns the explicit context start-term cutoff when set.
func FirstTermCutoffFor(ctx context.Context) (year int, season string, orderKey int, explicit bool) {
	if ctx != nil {
		if cutoff, ok := ctx.Value(firstTermOrderContextKey{}).(firstTermCutoff); ok && cutoff.orderKey > 0 {
			return cutoff.year, cutoff.season, cutoff.orderKey, true
		}
	}
	return firstTermYear, firstTermSeason, FirstTermOrderKey(), false
}

// FirstTermOrderKeyFor returns the context-resolved start-term lower bound or the baseline default.
func FirstTermOrderKeyFor(ctx context.Context) int {
	_, _, orderKey, _ := FirstTermCutoffFor(ctx)
	return orderKey
}

// StartTermCutoff resolves the active inclusive lower-bound term for a school.
func (s *Service) StartTermCutoff(ctx context.Context, school string) (year int, season string, orderKey int, err error) {
	if s == nil || s.Policies == nil {
		return firstTermYear, firstTermSeason, FirstTermOrderKey(), nil
	}
	label, err := (policy.Getter[string]{Store: s.Policies, Key: PolicyPlatformStartTermOrderKey}).Get(ctx, school)
	if err != nil {
		return 0, "", 0, ErrUnavailable
	}
	year, season, orderKey, ok := ParseTermOrderKeyLabel(label)
	if !ok {
		return 0, "", 0, ErrUnavailable
	}
	return year, season, orderKey, nil
}

// SyncInterval resolves the configured school catalog sync interval.
func (s *Service) SyncInterval(ctx context.Context, school string) (time.Duration, error) {
	if s == nil || s.Policies == nil {
		return defaultSyncIntervalSeconds * time.Second, nil
	}
	seconds, err := (policy.Getter[int]{Store: s.Policies, Key: PolicySyncIntervalSeconds}).Get(ctx, school)
	if err != nil || seconds < 300 || seconds > 604800 {
		return 0, ErrUnavailable
	}
	return time.Duration(seconds) * time.Second, nil
}
