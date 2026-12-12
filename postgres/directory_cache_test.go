package postgres

import (
	"context"
	"testing"
	"time"
)

func TestDirectoryCacheReleasesFailedBuilder(t *testing.T) {
	cache := new(Repository).directoryCache()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("builder panic was swallowed")
			}
		}()
		_, _ = cache.get(t.Context(), "course", 1, false, func() (*directorySelection, int, error) { panic("builder") })
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := cache.get(ctx, "course", 1, false, func() (*directorySelection, int, error) { return &directorySelection{}, 1, nil })
	if err != nil || got == nil {
		t.Fatalf("retry after panic: %v", err)
	}
}

func TestDirectoryCacheHonorsPinnedBudgetAndNewerRevision(t *testing.T) {
	repo := new(Repository)
	cache := repo.directoryCache()
	read := func(key string, rev int64, pin bool, size int) *directorySelection {
		value, err := cache.get(t.Context(), key, rev, pin, func() (*directorySelection, int, error) { return &directorySelection{VariantCount: rev}, size, nil })
		if err != nil || value.VariantCount != rev {
			t.Fatal("wrong revision", err)
		}
		return value
	}
	read("filter", 1, false, 10)
	full := read("all", 2, true, directoryCacheBytes)
	read("filter", 2, false, 10)
	read("all", 1, true, 5)
	if read("all", 2, true, directoryCacheBytes) != full {
		t.Fatal("newer pinned revision displaced")
	}
	if m := repo.DirectoryCacheMetrics(); m.Bytes != directoryCacheBytes || m.Entries != 1 || m.Evictions != 1 {
		t.Fatalf("budget: %+v", m)
	}
	read("all", 3, true, 12)
	if m := repo.DirectoryCacheMetrics(); m.Bytes != 12 || m.Evictions != 1 {
		t.Fatalf("replacement: %+v", m)
	}
}
