package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

// Only catalog-owned membership is cached. Every request checks its transactional
// generation. Ratings, heat, authority decisions and personal data are not cached.
const directoryCacheBytes = 64 << 20
const directoryCacheEntries = 32
const directoryPinnedEntries = 16

type directoryCandidate struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Departments []string `json:"departments"`
	Categories  []string `json:"categories"`
	Natures     []string `json:"natures"`
}
type directorySelection struct {
	NatureFacets     []c.DirectoryFacet   `json:"nature_facets"`
	VariantCount     int64                `json:"variant_count"`
	Candidates       []directoryCandidate `json:"candidates"`
	FacetTotal       int64                `json:"facet_total"`
	CategoryFacets   []c.DirectoryFacet   `json:"category_facets"`
	CategoryMembers  map[string][]string  `json:"category_members"`
	DepartmentFacets []c.DirectoryFacet   `json:"department_facets"`
}
type directoryCacheEntry struct {
	selection *directorySelection
	revision  int64
	bytes     int
	used      uint64
	expires   time.Time
}
type directoryCache struct {
	mu                      sync.Mutex
	pinned                  map[string]directoryCacheEntry
	entries                 map[string]directoryCacheEntry
	building                map[string]chan struct{}
	used                    uint64
	bytes                   int
	hits, misses, evictions uint64
}

func (r *Repository) directoryCache() *directoryCache {
	r.directoryOnce.Do(func() {
		r.directoryData = &directoryCache{
			pinned:   map[string]directoryCacheEntry{},
			entries:  map[string]directoryCacheEntry{},
			building: map[string]chan struct{}{},
		}
	})
	return r.directoryData
}

func (r *Repository) DirectoryCacheMetrics() c.DirectoryCacheMetrics {
	cache := r.directoryCache()
	cache.mu.Lock()
	entries := len(cache.pinned) + len(cache.entries)
	bytes := cache.bytes
	defer cache.mu.Unlock()
	return c.DirectoryCacheMetrics{
		Hits:      cache.hits,
		Misses:    cache.misses,
		Evictions: cache.evictions,
		Entries:   entries,
		Bytes:     bytes,
	}
}

func (r *Repository) OperationalMetrics(ctx context.Context, now time.Time) (c.OperationalMetrics, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	out := c.OperationalMetrics{
		Cache:       r.DirectoryCacheMetrics(),
		Projections: []c.SchoolProjectionMetrics{},
	}
	q := db.New(r.Pool)
	outboxQueue := r.outboxQueue()
	if outboxQueue == nil {
		return c.OperationalMetrics{}, c.ErrUnavailable
	}
	stats, err := outboxQueue.BacklogStats(ctx, r.Pool)
	if err != nil {
		return c.OperationalMetrics{}, safe(err)
	}
	out.PendingOutboxEvents = stats.PendingCount
	rows, err := q.ListOperationalProjectionMetrics(ctx)
	if err != nil {
		return c.OperationalMetrics{}, safe(err)
	}
	for _, row := range rows {
		item := c.SchoolProjectionMetrics{
			SchoolID:          row.SchoolID,
			Version:           row.Version,
			LastFailureReason: row.LastFailureReason,
		}
		if row.BuiltAt.Valid {
			t := row.BuiltAt.Time.UTC()
			item.BuiltAt = &t
			if age := int64(now.Sub(t).Seconds()); age > 0 {
				item.AgeSeconds = age
			}
		}
		if row.FailedAt.Valid {
			t := row.FailedAt.Time.UTC()
			item.LastFailedAt = &t
		}
		out.Projections = append(out.Projections, item)
	}
	return out, nil
}

func (cache *directoryCache) evictOldest(pool map[string]directoryCacheEntry) bool {
	oldestKey := ""
	var oldest uint64
	for k, entry := range pool {
		if oldestKey == "" || entry.used < oldest {
			oldestKey, oldest = k, entry.used
		}
	}
	if oldestKey == "" {
		return false
	}
	cache.bytes -= pool[oldestKey].bytes
	delete(pool, oldestKey)
	cache.evictions++
	return true
}

func (cache *directoryCache) get(ctx context.Context, key string, revision int64, pin bool, build func() (*directorySelection, int, error)) (*directorySelection, error) {
	if cache == nil {
		value, _, err := build()
		return value, err
	}
	for {
		cache.mu.Lock()
		cache.used++
		pool := cache.entries
		if pin {
			pool = cache.pinned
		}
		if entry, ok := pool[key]; ok && entry.revision == revision && time.Now().Before(entry.expires) {
			entry.used = cache.used
			pool[key] = entry
			cache.hits++
			cache.mu.Unlock()
			return entry.selection, nil
		}
		if ready, ok := cache.building[key]; ok {
			cache.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ready:
				continue
			}
		}
		ready := make(chan struct{})
		cache.building[key] = ready
		cache.misses++
		cache.mu.Unlock()
		value, size, err := build()
		cache.mu.Lock()
		if err == nil && size <= directoryCacheBytes {
			pool := cache.entries
			if pin {
				pool = cache.pinned
			}
			old, exists := pool[key]
			// A slow transaction cannot replace a newer committed generation.
			if !exists || old.revision <= revision {
				if exists {
					cache.bytes -= old.bytes
					delete(pool, key)
				}
				if pin {
					for cache.bytes+size > directoryCacheBytes && cache.evictOldest(cache.entries) {
					}
					for len(cache.pinned) >= directoryPinnedEntries || cache.bytes+size > directoryCacheBytes {
						if !cache.evictOldest(cache.pinned) {
							break
						}
					}
					cache.used++
					cache.pinned[key] = directoryCacheEntry{value, revision, size, cache.used, time.Now().Add(5 * time.Minute)}
					cache.bytes += size
				} else {
					for len(cache.entries) >= directoryCacheEntries || cache.bytes+size > directoryCacheBytes {
						if !cache.evictOldest(cache.entries) {
							break
						}
					}
					if len(cache.entries) < directoryCacheEntries && cache.bytes+size <= directoryCacheBytes {
						cache.used++
						cache.entries[key] = directoryCacheEntry{value, revision, size, cache.used, time.Now().Add(5 * time.Minute)}
						cache.bytes += size
					}
				}
			}
		}
		delete(cache.building, key)
		close(ready)
		cache.mu.Unlock()
		return value, err
	}
}

func (t *transaction) directorySelection(q c.DirectoryQuery) (*directorySelection, error) {
	var revision, pendingHomepageRevision int64
	if t.projectionRead {
		var err error
		if q.Kind == "teacher" {
			revision, pendingHomepageRevision, err = t.projectionVersionWithHomepageRevocations(q.SchoolID)
		} else {
			revision, err = t.projectionVersion(q.SchoolID)
		}
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		revision, err = t.q.GetDirectoryRevision(t.ctx)
		if err != nil {
			return nil, safe(err)
		}
	}
	input, err := json.Marshal([]any{q.Kind, q.SchoolID, q.Query, q.DepartmentID, q.DepartmentIDs, q.CategoryID, q.CategoryIDs, q.NatureID, q.TeacherID, q.CreditsMin, q.CreditsMax, t.requireTeacherDirectory, t.projectionRead, pendingHomepageRevision})
	if err != nil {
		return nil, c.ErrInput
	}
	hash := sha256.Sum256(input)
	key := hex.EncodeToString(hash[:])
	unfiltered := q.Query == "" && q.DepartmentID == "" && len(q.DepartmentIDs) == 0 && q.CategoryID == "" && len(q.CategoryIDs) == 0 && q.NatureID == "" && q.TeacherID == "" && q.CreditsMin == nil && q.CreditsMax == nil
	return t.directoryData.get(t.ctx, key, revision, unfiltered, func() (*directorySelection, int, error) {
		var raw []byte
		var query string
		var args []any
		var err error
		if t.projectionRead {
			query, args, err = projectedSelectionQuery(q, revision, pendingHomepageRevision != 0)
			if unfiltered && pendingHomepageRevision == 0 {
				// Older publications stored candidates without their nature memberships.
				// Recompute them from the same immutable version on the first cache miss.
				raw, err = t.q.GetProjectedSelectionCached(t.ctx, db.GetProjectedSelectionCachedParams{
					Version: revision,
					Kind:    q.Kind,
				})
				if err != nil {
					return nil, 0, safe(err)
				}
			}
		} else {
			query, args, err = directorySelectionQuery(q)
		}
		if err != nil {
			return nil, 0, err
		}
		if raw == nil {
			if err = t.tx.QueryRow(t.ctx, query, append([]any{pgx.QueryExecModeExec}, args...)...).Scan(&raw); err != nil {
				return nil, 0, safe(err)
			}
		}
		if len(raw) > 32<<20 {
			return nil, 0, c.ErrUnavailable
		}
		var value directorySelection
		if json.Unmarshal(raw, &value) != nil || len(value.Candidates) > 100000 || value.VariantCount > 500000 {
			return nil, 0, c.ErrUnavailable
		}
		return &value, len(raw) * 3, nil
	})
}
