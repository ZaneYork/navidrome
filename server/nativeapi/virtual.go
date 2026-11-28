package nativeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/deluan/rest"
	"github.com/go-chi/chi/v5"
	virtualsvc "github.com/navidrome/navidrome/core/virtual"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/utils/req"
)

type virtualSongRepository struct {
	model.ResourceRepository
	ctx     context.Context
	virtual virtualsvc.Service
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

func extractTitleFilter(options []rest.QueryOptions) string {
	if len(options) == 0 || options[0].Filters == nil {
		return ""
	}
	raw, ok := options[0].Filters["title"]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case []string:
		if len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
	}
	return ""
}

func (r *virtualSongRepository) ReadAll(options ...rest.QueryOptions) (any, error) {
	res, err := r.ResourceRepository.ReadAll(options...)
	if err != nil || r.virtual == nil || !r.virtual.Enabled() {
		return res, err
	}
	query := extractTitleFilter(options)
	if query == "" {
		return res, nil
	}
	mfs, ok := res.(model.MediaFiles)
	if !ok {
		return res, nil
	}
	var offset, limit int
	if len(options) > 0 {
		offset = options[0].Offset
		limit = options[0].Max
	}
	merged, activated, vErr := r.virtual.SearchIfNeeded(r.ctx, query, offset, mfs, limit)
	if vErr == nil && activated {
		return merged, nil
	}
	return res, nil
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
		scope := req.Params(r).StringOr("scope", "unused")
		if scope != "unused" {
			http.Error(w, "invalid scope: expected 'unused'", http.StatusBadRequest)
			return
		}
		res, err := svc.CleanUnusedTracks(r.Context())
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
