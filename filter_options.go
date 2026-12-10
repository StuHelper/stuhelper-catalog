package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/StuHelper/stuhelper-platform/cache"
	"github.com/StuHelper/stuhelper-platform/transport"
)

type FilterOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

type FilterOptions struct {
	Kind        string         `json:"kind"`
	Total       int64          `json:"total"`
	Departments []FilterOption `json:"departments"`
	Categories  []FilterOption `json:"categories"`
	Natures     []FilterOption `json:"natures"`
}

type FilterOptionsTransaction interface {
	FilterOptions(kind, school string) (FilterOptions, error)
}

// FilterOptionsVersionReader returns a revision token that changes whenever
// the school's visible directory filter options may have changed.
type FilterOptionsVersionReader interface {
	FilterOptionsVersion(ctx context.Context, kind, school string) (string, error)
}

type filterOptionsCacheEntry struct {
	value   FilterOptions
	payload transport.EncodedPayload
}

type cachedReadPayload struct {
	viewed  *Object
	payload transport.EncodedPayload
}

type staleFilterOptionsRead struct {
	entry filterOptionsCacheEntry
}

func (e *staleFilterOptionsRead) Error() string { return "stale filter options snapshot" }

type staleCatalogRead struct {
	entry cachedReadPayload
}

func (e *staleCatalogRead) Error() string { return "stale catalog read snapshot" }

func (s *Service) initReadCaches() {
	s.filterCacheOnce.Do(func() {
		s.filterCache = cache.New[string, filterOptionsCacheEntry](256, 30*time.Second, func() time.Time { return s.now() })
		s.readPayloadCache = cache.New[string, cachedReadPayload](4096, 30*time.Second, func() time.Time { return s.now() })
	})
}

func (s *Service) filterOptionsCache() *cache.ReadThroughCache[string, filterOptionsCacheEntry] {
	s.initReadCaches()
	return s.filterCache
}

func (s *Service) payloadCache() *cache.ReadThroughCache[string, cachedReadPayload] {
	s.initReadCaches()
	return s.readPayloadCache
}

func (s *Service) readFilterOptionsEntry(ctx context.Context, p Principal, kind, school string) (filterOptionsCacheEntry, error) {
	if teachingDetail(kind) {
		return filterOptionsCacheEntry{}, ErrForbidden
	}
	if kind != "course" && kind != "teacher" {
		return filterOptionsCacheEntry{}, ErrInput
	}
	school, err := s.readScope(ctx, p, school)
	if err != nil {
		return filterOptionsCacheEntry{}, err
	}
	_, _, cutoffKey, cutoffErr := s.StartTermCutoff(ctx, school)
	if cutoffErr != nil {
		return filterOptionsCacheEntry{}, cutoffErr
	}
	load := func(loadCtx context.Context) (filterOptionsCacheEntry, error) {
		var out FilterOptions
		err := s.Repo.Transaction(loadCtx, func(t Transaction) error {
			port, ok := t.(FilterOptionsTransaction)
			if !ok {
				return ErrUnavailable
			}
			var txErr error
			out, txErr = port.FilterOptions(kind, school)
			return txErr
		})
		if err != nil {
			return filterOptionsCacheEntry{}, err
		}
		payload, encErr := transport.EncodeJSONPayload("pending", out)
		if encErr != nil {
			return filterOptionsCacheEntry{}, ErrUnavailable
		}
		sum := sha256.Sum256(payload.RawJSON)
		payload.ETagRevision = fmt.Sprintf("fo:%d:%s", cutoffKey, hex.EncodeToString(sum[:16]))
		return filterOptionsCacheEntry{value: out, payload: payload}, nil
	}
	if versioner, ok := s.Repo.(FilterOptionsVersionReader); ok {
		ver, verErr := versioner.FilterOptionsVersion(ctx, kind, school)
		if verErr != nil {
			return filterOptionsCacheEntry{}, verErr
		}
		key := fmt.Sprintf("%s:%s:%d:%s", school, kind, cutoffKey, ver)
		entry, err := s.filterOptionsCache().Get(ctx, key, func(loadCtx context.Context) (filterOptionsCacheEntry, error) {
			loaded, loadErr := load(loadCtx)
			if loadErr != nil {
				return filterOptionsCacheEntry{}, loadErr
			}
			afterVer, afterErr := versioner.FilterOptionsVersion(loadCtx, kind, school)
			if afterErr != nil || afterVer != ver {
				return filterOptionsCacheEntry{}, &staleFilterOptionsRead{entry: loaded}
			}
			return loaded, nil
		})
		if err != nil {
			var stale *staleFilterOptionsRead
			if errors.As(err, &stale) {
				return stale.entry, nil
			}
			return filterOptionsCacheEntry{}, err
		}
		return entry, nil
	}
	return load(ctx)
}

// ReadFilterOptions describes the complete visible directory. Selection-specific
// facets stay on ReadDirectory, so picking a filter cannot remove other choices.
func (s *Service) ReadFilterOptions(ctx context.Context, p Principal, kind, school string) (FilterOptions, error) {
	entry, err := s.readFilterOptionsEntry(ctx, p, kind, school)
	return entry.value, err
}

// ReadFilterOptionsEncoded returns the pre-encoded JSON bytes and ETag revision
// after live authorization checks so HTTP handlers can respond with 304/200
// without re-marshaling on L3 cache hits.
func (s *Service) ReadFilterOptionsEncoded(ctx context.Context, p Principal, kind, school string) (transport.EncodedPayload, error) {
	entry, err := s.readFilterOptionsEntry(ctx, p, kind, school)
	return entry.payload, err
}

func (s *Service) readCachedEntry(ctx context.Context, p Principal, kindTag, itemKey string, load func(context.Context, string, int) (any, *Object, error)) (cachedReadPayload, error) {
	school, err := s.readScope(ctx, p, "")
	if err != nil {
		return cachedReadPayload{}, err
	}
	_, _, cutoffKey, cutoffErr := s.StartTermCutoff(ctx, school)
	if cutoffErr != nil {
		return cachedReadPayload{}, cutoffErr
	}
	if versioner, ok := s.Repo.(FilterOptionsVersionReader); ok {
		ver, verErr := versioner.FilterOptionsVersion(ctx, "course", school)
		if verErr != nil {
			return cachedReadPayload{}, verErr
		}
		key := fmt.Sprintf("%s:%s:%d:%s:%s", kindTag, school, cutoffKey, ver, itemKey)
		entry, err := s.payloadCache().Get(ctx, key, func(loadCtx context.Context) (cachedReadPayload, error) {
			v, viewed, err := load(loadCtx, school, cutoffKey)
			if err != nil {
				return cachedReadPayload{}, err
			}
			payload, encErr := transport.EncodeJSONPayload("pending", v)
			if encErr != nil {
				return cachedReadPayload{}, ErrUnavailable
			}
			sum := sha256.Sum256(payload.RawJSON)
			payload.ETagRevision = fmt.Sprintf("%s:%d:%s", kindTag, cutoffKey, hex.EncodeToString(sum[:16]))
			loaded := cachedReadPayload{viewed: viewed, payload: payload}
			afterVer, afterErr := versioner.FilterOptionsVersion(loadCtx, "course", school)
			if afterErr != nil || afterVer != ver {
				return cachedReadPayload{}, &staleCatalogRead{entry: loaded}
			}
			return loaded, nil
		})
		if err != nil {
			var stale *staleCatalogRead
			if errors.As(err, &stale) {
				return stale.entry, nil
			}
			return cachedReadPayload{}, err
		}
		return entry, nil
	}
	v, viewed, err := load(ctx, school, cutoffKey)
	if err != nil {
		return cachedReadPayload{}, err
	}
	payload, encErr := transport.EncodeJSONPayload("pending", v)
	if encErr != nil {
		return cachedReadPayload{}, ErrUnavailable
	}
	sum := sha256.Sum256(payload.RawJSON)
	payload.ETagRevision = hex.EncodeToString(sum[:16])
	return cachedReadPayload{viewed: viewed, payload: payload}, nil
}

// ReadEncoded serves GET /api/v1/catalog/objects/{id} via live authorization,
// start-term cutoff + school revision key, and L3 EncodedPayload cache while
// still recording per-viewer view and recent-course history on every read.
func (s *Service) ReadEncoded(ctx context.Context, p Principal, id string) (transport.EncodedPayload, error) {
	entry, err := s.readCachedEntry(ctx, p, "obj", id, func(loadCtx context.Context, school string, floor int) (any, *Object, error) {
		obj, err := s.readObjectInSchool(loadCtx, school, floor, id)
		if err != nil {
			return nil, nil, err
		}
		cp := obj
		return obj, &cp, nil
	})
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	if entry.viewed != nil {
		s.recordView(ctx, p, *entry.viewed)
		s.recordRecentCourse(ctx, p, *entry.viewed)
	}
	return entry.payload, nil
}

// ReadSummaryEncoded serves GET /api/v1/catalog/objects/{id}/summary via live
// authorization, start-term cutoff + school revision key, and L3 EncodedPayload
// cache while preserving per-viewer view and recent-course history.
func (s *Service) ReadSummaryEncoded(ctx context.Context, p Principal, id string) (transport.EncodedPayload, error) {
	entry, err := s.readCachedEntry(ctx, p, "sum", id, func(loadCtx context.Context, school string, floor int) (any, *Object, error) {
		sum, err := s.loadPublicSummaryInSchool(loadCtx, school, floor, id, false)
		if err != nil {
			return nil, nil, err
		}
		cp := sum.Object
		return sum, &cp, nil
	})
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	if entry.viewed != nil {
		s.recordView(ctx, p, *entry.viewed)
		s.recordRecentCourse(ctx, p, *entry.viewed)
	}
	return entry.payload, nil
}

// ReadLookupEncoded serves GET /api/v1/catalog/objects/lookup via live
// authorization, start-term cutoff + school revision key, and L3 EncodedPayload cache.
func (s *Service) ReadLookupEncoded(ctx context.Context, p Principal, ids []string) (transport.EncodedPayload, error) {
	entry, err := s.readCachedEntry(ctx, p, "lkp", strings.Join(ids, ","), func(loadCtx context.Context, school string, floor int) (any, *Object, error) {
		v, err := s.readLookupInSchool(loadCtx, school, floor, ids)
		return v, nil, err
	})
	return entry.payload, err
}

func hashQueryKey(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", ErrInput
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16]), nil
}

func (s *Service) readScopedEncoded(ctx context.Context, p Principal, requestedSchool, kindTag, itemKey string, load func(context.Context, string) (any, error)) (transport.EncodedPayload, error) {
	school, err := s.readScope(ctx, p, requestedSchool)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	_, _, cutoffKey, cutoffErr := s.StartTermCutoff(ctx, school)
	if cutoffErr != nil {
		return transport.EncodedPayload{}, cutoffErr
	}
	if versioner, ok := s.Repo.(FilterOptionsVersionReader); ok {
		ver, verErr := versioner.FilterOptionsVersion(ctx, "course", school)
		if verErr != nil {
			return transport.EncodedPayload{}, verErr
		}
		key := fmt.Sprintf("%s:%s:%d:%s:%s", kindTag, school, cutoffKey, ver, itemKey)
		entry, err := s.payloadCache().Get(ctx, key, func(loadCtx context.Context) (cachedReadPayload, error) {
			v, err := load(loadCtx, school)
			if err != nil {
				return cachedReadPayload{}, err
			}
			payload, encErr := transport.EncodeJSONPayload("pending", v)
			if encErr != nil {
				return cachedReadPayload{}, ErrUnavailable
			}
			sum := sha256.Sum256(payload.RawJSON)
			payload.ETagRevision = fmt.Sprintf("%s:%d:%s", kindTag, cutoffKey, hex.EncodeToString(sum[:16]))
			loaded := cachedReadPayload{payload: payload}
			afterVer, afterErr := versioner.FilterOptionsVersion(loadCtx, "course", school)
			if afterErr != nil || afterVer != ver {
				return cachedReadPayload{}, &staleCatalogRead{entry: loaded}
			}
			return loaded, nil
		})
		if err != nil {
			var stale *staleCatalogRead
			if errors.As(err, &stale) {
				return stale.entry.payload, nil
			}
			return transport.EncodedPayload{}, err
		}
		return entry.payload, nil
	}
	v, err := load(ctx, school)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	payload, encErr := transport.EncodeJSONPayload("pending", v)
	if encErr != nil {
		return transport.EncodedPayload{}, ErrUnavailable
	}
	sum := sha256.Sum256(payload.RawJSON)
	payload.ETagRevision = fmt.Sprintf("%s:%d:%s", kindTag, cutoffKey, hex.EncodeToString(sum[:16]))
	return payload, nil
}

// ReadListEncoded serves GET /api/v1/catalog/objects via live authorization,
// school revision key, and L3 EncodedPayload cache.
func (s *Service) ReadListEncoded(ctx context.Context, p Principal, f Filter) (transport.EncodedPayload, error) {
	itemKey, err := hashQueryKey(f)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	return s.readScopedEncoded(ctx, p, f.SchoolID, "lst", itemKey, func(loadCtx context.Context, _ string) (any, error) {
		return s.ReadList(loadCtx, p, f)
	})
}

// ReadDirectoryEncoded serves GET /api/v1/catalog/directory via live authorization,
// school revision key, and L3 EncodedPayload cache.
func (s *Service) ReadDirectoryEncoded(ctx context.Context, p Principal, q DirectoryQuery) (transport.EncodedPayload, error) {
	itemKey, err := hashQueryKey(q)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	return s.readScopedEncoded(ctx, p, q.SchoolID, "dir", itemKey, func(loadCtx context.Context, _ string) (any, error) {
		return s.ReadDirectory(loadCtx, p, q)
	})
}
