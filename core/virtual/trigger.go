package virtual

import (
	"strings"
	"sync"
	"time"
)

type triggerKey struct {
	userID string
	query  string
}

// SearchTrigger decides whether a search request should invoke the virtual provider:
//   - Activate automatically when local results are empty (with a short negative-result cache), OR
//   - Force-activate when the same user searches the identical keyword consecutively within [minGap, maxWindow].
type SearchTrigger struct {
	mu           sync.Mutex
	lastSearches map[triggerKey]time.Time
	emptyCache   map[triggerKey]time.Time
	minGap       func() time.Duration
	maxWindow    func() time.Duration
	negativeTTL  time.Duration
	nowFn        func() time.Time
}

func NewSearchTrigger(minGap, maxWindow func() time.Duration) *SearchTrigger {
	return &SearchTrigger{
		lastSearches: make(map[triggerKey]time.Time),
		emptyCache:   make(map[triggerKey]time.Time),
		minGap:       minGap,
		maxWindow:    maxWindow,
		negativeTTL:  60 * time.Second,
		nowFn:        time.Now,
	}
}

func normalizeTriggerQuery(query string) string {
	q := strings.TrimSpace(query)
	q = strings.TrimSuffix(q, "*")
	return strings.ToLower(strings.TrimSpace(q))
}

func (t *SearchTrigger) ShouldActivate(userID, query string, offset, localCount int) (activate bool, forced bool) {
	if offset > 0 {
		return false, false
	}
	norm := normalizeTriggerQuery(query)
	if norm == "" || norm == `""` {
		return false, false
	}

	now := t.nowFn()
	minGap := t.minGap()
	if minGap <= 0 {
		minGap = 1500 * time.Millisecond
	}
	maxWindow := t.maxWindow()
	if maxWindow <= minGap {
		maxWindow = 30 * time.Second
	}

	key := triggerKey{userID: userID, query: norm}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.pruneLocked(now, maxWindow)

	last, seen := t.lastSearches[key]
	if seen {
		elapsed := now.Sub(last)
		if elapsed < minGap {
			// Coalesce concurrent requests from a single client search action.
			if localCount == 0 {
				if emptyAt, hasEmpty := t.emptyCache[key]; hasEmpty && now.Sub(emptyAt) < t.negativeTTL {
					return false, false
				}
				return true, false
			}
			return false, false
		}
		if elapsed <= maxWindow {
			delete(t.lastSearches, key)
			delete(t.emptyCache, key)
			return true, true
		}
	}

	t.lastSearches[key] = now
	if localCount == 0 {
		if emptyAt, hasEmpty := t.emptyCache[key]; hasEmpty && now.Sub(emptyAt) < t.negativeTTL {
			return false, false
		}
		return true, false
	}
	return false, false
}

// RecordEmptyResult caches that a remote query returned zero tracks so immediate duplicate
// empty-local queries do not spam the upstream provider (still overridable by an explicit repeat search).
func (t *SearchTrigger) RecordEmptyResult(userID, query string) {
	norm := normalizeTriggerQuery(query)
	if norm == "" || norm == `""` {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.emptyCache[triggerKey{userID: userID, query: norm}] = t.nowFn()
}

// ClearQueryState clears per-user repeat-window and negative cache entries for a query
// when an explicit force search overrides normal suppression.
func (t *SearchTrigger) ClearQueryState(userID, query string) {
	norm := normalizeTriggerQuery(query)
	if norm == "" || norm == `""` {
		return
	}
	key := triggerKey{userID: userID, query: norm}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.lastSearches, key)
	delete(t.emptyCache, key)
}

// ParsedSearchQuery describes how a user-entered search string maps to virtual search activation.
type ParsedSearchQuery struct {
	Raw              string
	Query            string
	ExplicitForce    bool
	SoftTrailingBang bool
}

// ParseSearchQuery parses explicit trigger tokens from a raw search query:
//   - Prefix '@' / '＠', suffix '！', or suffix '!!' => ExplicitForce = true
//   - Single trailing ASCII '!' => SoftTrailingBang = true (forces only if Raw has 0 local hits)
func ParseSearchQuery(raw string) ParsedSearchQuery {
	s := strings.TrimSpace(raw)
	if s == "" || s == `""` {
		return ParsedSearchQuery{}
	}
	s = strings.TrimSpace(strings.TrimSuffix(s, "*"))
	if s == "" || s == `""` {
		return ParsedSearchQuery{}
	}
	rawBase := s

	explicit := false
	for {
		switch {
		case strings.HasPrefix(s, "@"):
			s = strings.TrimSpace(strings.TrimPrefix(s, "@"))
			explicit = true
		case strings.HasPrefix(s, "＠"):
			s = strings.TrimSpace(strings.TrimPrefix(s, "＠"))
			explicit = true
		default:
			goto checkedPrefix
		}
	}
checkedPrefix:

	if strings.HasSuffix(s, "！") {
		s = strings.TrimSpace(strings.TrimRight(s, "！!"))
		explicit = true
	} else if strings.HasSuffix(s, "!!") {
		s = strings.TrimSpace(strings.TrimRight(s, "!"))
		explicit = true
	}

	if explicit {
		if s == "" {
			return ParsedSearchQuery{Raw: rawBase}
		}
		return ParsedSearchQuery{
			Raw:           rawBase,
			Query:         s,
			ExplicitForce: true,
		}
	}

	if strings.HasSuffix(s, "!") {
		cleaned := strings.TrimSpace(strings.TrimSuffix(s, "!"))
		if cleaned == "" {
			return ParsedSearchQuery{Raw: rawBase}
		}
		return ParsedSearchQuery{
			Raw:              rawBase,
			Query:            cleaned,
			SoftTrailingBang: true,
		}
	}

	return ParsedSearchQuery{
		Raw:   rawBase,
		Query: rawBase,
	}
}

func (t *SearchTrigger) pruneLocked(now time.Time, maxWindow time.Duration) {
	if len(t.lastSearches) <= 1024 && len(t.emptyCache) <= 1024 {
		return
	}
	cutoff := maxWindow * 2
	for k, ts := range t.lastSearches {
		if now.Sub(ts) > cutoff {
			delete(t.lastSearches, k)
		}
	}
	for k, ts := range t.emptyCache {
		if now.Sub(ts) > t.negativeTTL {
			delete(t.emptyCache, k)
		}
	}
}
