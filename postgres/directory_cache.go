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
	"github.com/hashicorp/golang-lru/v2/simplelru"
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
	expires   time.Time
}
type directoryCache struct {
	mu                      sync.Mutex
	pinned                  *simplelru.LRU[string, directoryCacheEntry]
	entries                 *simplelru.LRU[string, directoryCacheEntry]
	building                map[string]chan struct{}
	bytes                   int
	pinnedBytes             int
	hits, misses, evictions uint64
}

func (r *Repository) directoryCache() *directoryCache {
	r.directoryOnce.Do(func() {
		cache := &directoryCache{building: make(map[string]chan struct{})}
		makePool := func(limit int, pin bool) *simplelru.LRU[string, directoryCacheEntry] {
			pool, err := simplelru.NewLRU(limit, func(_ string, entry directoryCacheEntry) {
				cache.bytes -= entry.bytes
				if pin {
					cache.pinnedBytes -= entry.bytes
				}
				cache.evictions++
			})
			if err != nil {
				panic(err)
			}
			return pool
		}
		cache.entries = makePool(directoryCacheEntries, false)
		cache.pinned = makePool(directoryPinnedEntries, true)
		r.directoryData = cache
	})
	return r.directoryData
}

func (r *Repository) DirectoryCacheMetrics() c.DirectoryCacheMetrics {
	cache := r.directoryCache()
	cache.mu.Lock()
	entries := cache.pinned.Len() + cache.entries.Len()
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

func (cache *directoryCache) get(ctx context.Context, key string, revision int64, pin bool, build func() (*directorySelection, int, error)) (*directorySelection, error) {
	if cache == nil {
		value, _, err := build()
		return value, err
	}
	for {
		cache.mu.Lock()
		pool := cache.entries
		if pin {
			pool = cache.pinned
		}
		if entry, ok := pool.Peek(key); ok && entry.revision == revision && time.Now().Before(entry.expires) {
			pool.Get(key)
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
		// A builder uses its caller's transaction. Waiters recheck their own
		// revision after wakeup and can abandon the wait independently.
		defer func() {
			cache.mu.Lock()
			delete(cache.building, key)
			close(ready)
			cache.mu.Unlock()
		}()
		value, size, err := build()
		if err == nil && size <= directoryCacheBytes {
			cache.store(key, pin, directoryCacheEntry{value, revision, size, time.Now().Add(5 * time.Minute)})
		}
		return value, err
	}
}

func (cache *directoryCache) store(key string, pin bool, entry directoryCacheEntry) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	pool := cache.entries
	if pin {
		pool = cache.pinned
	}
	// Updating an existing key does not run the LRU eviction callback.
	previous, exists := pool.Peek(key)
	if exists && previous.revision > entry.revision {
		return
	}
	if !pin && cache.pinnedBytes+entry.bytes > directoryCacheBytes {
		return
	}
	if exists {
		cache.bytes -= previous.bytes
	}
	if pin {
		cache.pinnedBytes += entry.bytes - previous.bytes
	}
	pool.Add(key, entry)
	cache.bytes += entry.bytes
	// Filtered pages make room for unfiltered pages, never the reverse.
	for cache.bytes > directoryCacheBytes {
		if cache.entries.Len() > 0 {
			cache.entries.RemoveOldest()
		} else {
			cache.pinned.RemoveOldest()
		}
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
