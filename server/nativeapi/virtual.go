package nativeapi

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/deluan/rest"
	"github.com/go-chi/chi/v5"
	"github.com/navidrome/navidrome/conf"
	virtualsvc "github.com/navidrome/navidrome/core/virtual"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/utils/req"
)

type virtualSongRepository struct {
	model.ResourceRepository
	ctx                context.Context
	virtual            virtualsvc.Service
	effectiveTitle     string
	virtualResultCount int
}

func (api *Router) addSongRoute(r chi.Router) {
	api.RX(r, "/song", func(ctx context.Context) rest.Repository {
		return &virtualSongRepository{
			ResourceRepository: api.ds.Resource(ctx, model.MediaFile{}),
			ctx:                ctx,
			virtual:            api.virtual,
		}
	}, false)
}

func (api *Router) addAlbumRoute(r chi.Router) {
	api.RX(r, "/album", func(ctx context.Context) rest.Repository {
		return &hantAlbumRepository{
			ResourceRepository: api.ds.Resource(ctx, model.Album{}),
		}
	}, false)
}

func extractFilterValue(options []rest.QueryOptions, key string) string {
	if len(options) == 0 || options[0].Filters == nil {
		return ""
	}
	raw, ok := options[0].Filters[key]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return ""
		}
		return v
	case []string:
		if len(v) > 0 && strings.TrimSpace(v[0]) != "" {
			return v[0]
		}
	}
	return ""
}

func cloneOptionsWithTitle(options []rest.QueryOptions, newTitle string) []rest.QueryOptions {
	cloned := make([]rest.QueryOptions, len(options))
	copy(cloned, options)
	if len(cloned) == 0 {
		cloned = []rest.QueryOptions{{Filters: map[string]any{"title": newTitle}}}
		return cloned
	}
	filters := make(map[string]any, len(cloned[0].Filters)+1)
	maps.Copy(filters, cloned[0].Filters)
	filters["title"] = newTitle
	cloned[0].Filters = filters
	return cloned
}

func extractLibraryIDFilter(options []rest.QueryOptions) []int {
	if len(options) == 0 || options[0].Filters == nil {
		return nil
	}
	raw, ok := options[0].Filters["library_id"]
	if !ok || raw == nil {
		return nil
	}
	var ids []int
	parseStr := func(s string) {
		for part := range strings.SplitSeq(s, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n > 0 {
				ids = append(ids, n)
			}
		}
	}
	switch v := raw.(type) {
	case int:
		if v > 0 {
			ids = append(ids, v)
		}
	case int64:
		if v > 0 {
			ids = append(ids, int(v))
		}
	case string:
		parseStr(v)
	case []string:
		for _, item := range v {
			parseStr(item)
		}
	case []int:
		for _, item := range v {
			if item > 0 {
				ids = append(ids, item)
			}
		}
	}
	return ids
}

func (r *virtualSongRepository) ReadAll(options ...rest.QueryOptions) (any, error) {
	virtualEnabled := r.virtual != nil && r.virtual.Enabled()
	adaptEnabled := conf.Server.Search.AdaptClientFilter
	hantAdapt := adaptEnabled && conf.Server.Search.HantWithHans
	if !virtualEnabled && !hantAdapt {
		return r.ResourceRepository.ReadAll(options...)
	}
	rawTitle := extractFilterValue(options, "title")
	if rawTitle == "" {
		return r.ResourceRepository.ReadAll(options...)
	}

	parsed := virtualsvc.ParseSearchQuery(rawTitle)
	readOpts := options
	if virtualEnabled && parsed.ExplicitForce && parsed.Query != "" {
		readOpts = cloneOptionsWithTitle(options, parsed.Query)
		r.effectiveTitle = parsed.Query
	}

	res, err := r.ResourceRepository.ReadAll(readOpts...)
	if err != nil {
		return res, err
	}
	mfs, ok := res.(model.MediaFiles)
	if !ok {
		return res, nil
	}
	if !virtualEnabled {
		return virtualsvc.AdaptForClientFilter(mfs, parsed, 0, false, true), nil
	}

	libIDs := extractLibraryIDFilter(readOpts)
	vlibID, hasVlib := r.virtual.VirtualLibraryID(r.ctx)
	allowVirtual := len(libIDs) == 0 || (hasVlib && slices.Contains(libIDs, vlibID))
	virtualOnly := hasVlib && len(libIDs) == 1 && libIDs[0] == vlibID
	if !allowVirtual {
		if adaptEnabled && (parsed.ExplicitForce || hantAdapt) {
			return virtualsvc.AdaptForClientFilter(mfs, parsed, vlibID, false, hantAdapt), nil
		}
		return res, nil
	}

	var offset, limit int
	if len(readOpts) > 0 {
		offset = readOpts[0].Offset
		limit = readOpts[0].Max
	}

	force := parsed.ExplicitForce || virtualOnly
	vQuery := parsed.Query
	if !force && parsed.SoftTrailingBang && len(mfs) == 0 && offset == 0 && parsed.Query != "" {
		force = true
		vQuery = parsed.Query
		r.effectiveTitle = parsed.Query
		strippedOpts := cloneOptionsWithTitle(options, parsed.Query)
		if localRes, lErr := r.ResourceRepository.ReadAll(strippedOpts...); lErr == nil {
			if localMFs, ok := localRes.(model.MediaFiles); ok {
				mfs = localMFs
			}
		}
	}

	merged, activated, vErr := r.virtual.SearchIfNeeded(r.ctx, vQuery, offset, mfs, limit, force)
	vlibID, _ = r.virtual.VirtualLibraryID(r.ctx)
	if vErr == nil && activated {
		if adaptEnabled {
			merged = virtualsvc.AdaptForClientFilter(merged, parsed, vlibID, true, hantAdapt)
		}
		r.virtualResultCount = len(merged)
		return merged, nil
	}
	if adaptEnabled && (parsed.ExplicitForce || hantAdapt) {
		return virtualsvc.AdaptForClientFilter(mfs, parsed, vlibID, false, hantAdapt), nil
	}
	return mfs, nil
}

type hantAlbumRepository struct {
	model.ResourceRepository
}

func (r *hantAlbumRepository) ReadAll(options ...rest.QueryOptions) (any, error) {
	res, err := r.ResourceRepository.ReadAll(options...)
	if err != nil || !conf.Server.Search.AdaptClientFilter || !conf.Server.Search.HantWithHans {
		return res, err
	}
	name := extractFilterValue(options, "name")
	if name == "" {
		return res, nil
	}
	albums, ok := res.(model.Albums)
	if !ok {
		return res, nil
	}
	return virtualsvc.AdaptAlbumsForClientFilter(albums, name, true), nil
}

type hantArtistRepository struct {
	model.ResourceRepository
}

func (r *hantArtistRepository) ReadAll(options ...rest.QueryOptions) (any, error) {
	res, err := r.ResourceRepository.ReadAll(options...)
	if err != nil || !conf.Server.Search.AdaptClientFilter || !conf.Server.Search.HantWithHans {
		return res, err
	}
	name := extractFilterValue(options, "name")
	if name == "" {
		return res, nil
	}
	artists, ok := res.(model.Artists)
	if !ok {
		return res, nil
	}
	return virtualsvc.AdaptArtistsForClientFilter(artists, name, true), nil
}

func (r *virtualSongRepository) Count(options ...rest.QueryOptions) (int64, error) {
	countOpts := options
	if r.effectiveTitle != "" {
		countOpts = cloneOptionsWithTitle(options, r.effectiveTitle)
	}
	cnt, err := r.ResourceRepository.Count(countOpts...)
	if err == nil && int64(r.virtualResultCount) > cnt {
		return int64(r.virtualResultCount), nil
	}
	return cnt, err
}

func (api *Router) addVirtualRoute(r chi.Router) {
	r.Route("/virtual", func(r chi.Router) {
		r.Get("/stats", getVirtualStats(api.virtual))
		r.Delete("/cache", cleanVirtualCache(api.virtual))
		r.Delete("/tracks", cleanUnusedVirtualTracks(api.virtual))
		r.Route("/promotions", func(r chi.Router) {
			r.Get("/candidates", listPromotionCandidates(api.virtual))
			r.Post("/approve", approvePromotions(api.virtual))
			r.Post("/dismiss", dismissPromotion(api.virtual))
		})
	})
}

func writeVirtualError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, model.ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, model.ErrValidation):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func getVirtualStats(svc virtualsvc.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			http.Error(w, "virtual service unavailable", http.StatusServiceUnavailable)
			return
		}
		stats, err := svc.Stats(r.Context())
		if err != nil {
			writeVirtualError(w, err)
			return
		}
		_ = rest.RespondWithJSON(w, http.StatusOK, stats)
	}
}

func cleanVirtualCache(svc virtualsvc.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			http.Error(w, "virtual service unavailable", http.StatusServiceUnavailable)
			return
		}
		p := req.Params(r)
		scope := p.StringOr("scope", "unreferenced")
		olderThanDays := p.IntOr("olderThanDays", 0)
		res, err := svc.CleanCache(r.Context(), scope, olderThanDays)
		if err != nil {
			writeVirtualError(w, err)
			return
		}
		_ = rest.RespondWithJSON(w, http.StatusOK, res)
	}
}

func cleanUnusedVirtualTracks(svc virtualsvc.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			http.Error(w, "virtual service unavailable", http.StatusServiceUnavailable)
			return
		}
		p := req.Params(r)
		scope := p.StringOr("scope", "unused")
		if scope != "unused" {
			http.Error(w, "invalid scope: expected 'unused'", http.StatusBadRequest)
			return
		}
		olderThanDays := p.IntOr("olderThanDays", 0)
		res, err := svc.CleanUnusedTracks(r.Context(), olderThanDays)
		if err != nil {
			writeVirtualError(w, err)
			return
		}
		_ = rest.RespondWithJSON(w, http.StatusOK, res)
	}
}

func listPromotionCandidates(svc virtualsvc.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			http.Error(w, "virtual service unavailable", http.StatusServiceUnavailable)
			return
		}
		p := req.Params(r)
		minPlays := p.IntOr("minPlays", 0)
		limit := p.IntOr("limit", 50)
		candidates, err := svc.ListPromotionCandidates(r.Context(), minPlays, limit)
		if err != nil {
			writeVirtualError(w, err)
			return
		}
		_ = rest.RespondWithJSON(w, http.StatusOK, candidates)
	}
}

func approvePromotions(svc virtualsvc.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			http.Error(w, "virtual service unavailable", http.StatusServiceUnavailable)
			return
		}
		var payload virtualsvc.PromoteRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		results, err := svc.ApprovePromotions(r.Context(), payload)
		if err != nil {
			writeVirtualError(w, err)
			return
		}
		_ = rest.RespondWithJSON(w, http.StatusOK, results)
	}
}

func dismissPromotion(svc virtualsvc.Service) http.HandlerFunc {
	type dismissPayload struct {
		MediaFileID string `json:"mediaFileId"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if svc == nil {
			http.Error(w, "virtual service unavailable", http.StatusServiceUnavailable)
			return
		}
		var payload dismissPayload
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if payload.MediaFileID == "" {
			http.Error(w, "mediaFileId is required", http.StatusBadRequest)
			return
		}
		if err := svc.DismissPromotion(r.Context(), payload.MediaFileID); err != nil {
			writeVirtualError(w, err)
			return
		}
		_ = rest.RespondWithJSON(w, http.StatusOK, map[string]string{"status": "dismissed", "mediaFileId": payload.MediaFileID})
	}
}
