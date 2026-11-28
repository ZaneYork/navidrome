package virtual

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/navidrome/navidrome/model"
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
	TrailingSpace    bool
	SoftTrailingBang bool
}

// ParseSearchQuery parses explicit trigger tokens from a raw search query:
//   - Prefix '@' / '＠', suffix '！', suffix '!!', or trailing whitespace => ExplicitForce = true
//   - Single trailing ASCII '!' => SoftTrailingBang = true (forces only if Raw has 0 local hits)
func ParseSearchQuery(raw string) ParsedSearchQuery {
	rawNoStar := strings.TrimSuffix(raw, "*")
	s := strings.TrimSpace(rawNoStar)
	if s == "" || s == `""` {
		return ParsedSearchQuery{}
	}
	rawBase := strings.TrimLeft(rawNoStar, " \t\u3000")
	hasTrailingSpace := strings.HasSuffix(rawNoStar, " ") ||
		strings.HasSuffix(rawNoStar, "\t") ||
		strings.HasSuffix(rawNoStar, "\u3000")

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

	if hasTrailingSpace {
		return ParsedSearchQuery{
			Raw:           rawBase,
			Query:         s,
			ExplicitForce: true,
			TrailingSpace: true,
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
		Query: s,
	}
}

func spliceTrailingWhitespace(title, keyword, wsSuffix string) (string, bool) {
	if keyword == "" || wsSuffix == "" {
		return title, false
	}
	idx := strings.Index(title, keyword)
	if idx < 0 {
		lowerTitle := strings.ToLower(title)
		lowerKw := strings.ToLower(keyword)
		if len(lowerTitle) == len(title) && len(lowerKw) == len(keyword) {
			if cand := strings.Index(lowerTitle, lowerKw); cand >= 0 &&
				utf8.ValidString(title[:cand]) &&
				utf8.ValidString(title[cand:cand+len(keyword)]) {
				idx = cand
			}
		}
	}
	if idx < 0 {
		return title, false
	}
	end := idx + len(keyword)
	return title[:end] + wsSuffix + title[end:], true
}

// AdaptForClientFilter returns a shallow-copied slice whose displayed titles ensure clients that
// re-filter search results locally (e.g. Musiver) keep explicit-trigger, virtual, and HantWithHans matches.
func AdaptForClientFilter(tracks model.MediaFiles, parsed ParsedSearchQuery, virtualLibID int, activated bool, hantWithHans bool) model.MediaFiles {
	if len(tracks) == 0 || parsed.Raw == "" || (!activated && !parsed.ExplicitForce && !hantWithHans) {
		return tracks
	}
	out := make(model.MediaFiles, len(tracks))
	copy(out, tracks)

	target := parsed.Raw
	lowerTarget := strings.ToLower(target)
	wsSuffix := parsed.Raw[len(strings.TrimRight(parsed.Raw, " \t\u3000")):]

	for i := range out {
		isVirtual := virtualLibID > 0 && out[i].LibraryID == virtualLibID
		var matched bool
		if parsed.ExplicitForce || parsed.SoftTrailingBang {
			matched = strings.Contains(strings.ToLower(out[i].Title), lowerTarget)
		} else {
			matched = strings.Contains(strings.ToLower(out[i].Title), lowerTarget) ||
				strings.Contains(strings.ToLower(out[i].Artist), lowerTarget) ||
				strings.Contains(strings.ToLower(out[i].Album), lowerTarget) ||
				strings.Contains(strings.ToLower(out[i].AlbumArtist), lowerTarget)
		}
		if matched {
			continue
		}

		switch {
		case parsed.TrailingSpace:
			if spliced, ok := spliceTrailingWhitespace(out[i].Title, parsed.Query, wsSuffix); ok &&
				strings.Contains(strings.ToLower(spliced), lowerTarget) {
				out[i].Title = spliced
			} else if isVirtual {
				out[i].Title += " [在线 " + target + "]"
			} else {
				out[i].Title += " [" + target + "]"
			}
		case parsed.ExplicitForce || parsed.SoftTrailingBang:
			if isVirtual {
				out[i].Title += " [在线·" + target + "]"
			} else {
				out[i].Title += " [" + target + "]"
			}
		default:
			if activated && isVirtual {
				out[i].Title += " [在线·" + target + "]"
			} else if hantWithHans {
				out[i].Title += " [" + target + "]"
			}
		}
	}
	return out
}

// AdaptAlbumsForClientFilter ensures cross-script (HantWithHans) album matches survive client-side filtering.
func AdaptAlbumsForClientFilter(albums model.Albums, rawQuery string, hantWithHans bool) model.Albums {
	if !hantWithHans || len(albums) == 0 {
		return albums
	}
	target := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rawQuery), "*"))
	if target == "" || target == `""` {
		return albums
	}
	lowerTarget := strings.ToLower(target)
	out := make(model.Albums, len(albums))
	copy(out, albums)
	for i := range out {
		if strings.Contains(strings.ToLower(out[i].Name), lowerTarget) ||
			strings.Contains(strings.ToLower(out[i].AlbumArtist), lowerTarget) {
			continue
		}
		out[i].Name += " [" + target + "]"
	}
	return out
}

// AdaptArtistsForClientFilter ensures cross-script (HantWithHans) artist matches survive client-side filtering.
func AdaptArtistsForClientFilter(artists model.Artists, rawQuery string, hantWithHans bool) model.Artists {
	if !hantWithHans || len(artists) == 0 {
		return artists
	}
	target := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rawQuery), "*"))
	if target == "" || target == `""` {
		return artists
	}
	lowerTarget := strings.ToLower(target)
	out := make(model.Artists, len(artists))
	copy(out, artists)
	for i := range out {
		if strings.Contains(strings.ToLower(out[i].Name), lowerTarget) {
			continue
		}
		out[i].Name += " [" + target + "]"
	}
	return out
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
