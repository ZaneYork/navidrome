package persistence

import (
	"context"
	"time"

	. "github.com/Masterminds/squirrel"
	"github.com/navidrome/navidrome/model"
	"github.com/pocketbase/dbx"
)

type virtualMediaRepository struct {
	sqlRepository
}

func NewVirtualMediaRepository(ctx context.Context, db dbx.Builder) model.VirtualMediaRepository {
	r := &virtualMediaRepository{}
	r.ctx = ctx
	r.db = db
	r.tableName = "virtual_media"
	r.registerModel(&model.VirtualMedia{}, nil)
	return r
}

func (r *virtualMediaRepository) Get(mediaFileID string) (*model.VirtualMedia, error) {
	sel := r.newSelect().Columns("*").Where(Eq{"media_file_id": mediaFileID})
	var res model.VirtualMedia
	err := r.queryOne(sel, &res)
	return &res, err
}

func (r *virtualMediaRepository) GetByExternal(provider, externalID string) (*model.VirtualMedia, error) {
	sel := r.newSelect().Columns("*").Where(Eq{"provider": provider, "external_id": externalID})
	var res model.VirtualMedia
	err := r.queryOne(sel, &res)
	return &res, err
}

func (r *virtualMediaRepository) Put(vm *model.VirtualMedia) error {
	now := time.Now()
	if vm.CreatedAt.IsZero() {
		vm.CreatedAt = now
	}
	vm.UpdatedAt = now
	if vm.PromotionStatus == "" {
		vm.PromotionStatus = model.PromotionStatusNone
	}
	if vm.PreferredFormat == "" {
		vm.PreferredFormat = "mp3"
	}

	sql := Expr(`
		insert into virtual_media (
			media_file_id, provider, external_id, search_keyword, cover_url,
			preferred_format, bitrate, cached_size, cached_at, last_played_at,
			promotion_status, promoted_to_id, promoted_at, created_at, updated_at
		) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		on conflict(media_file_id) do update set
			search_keyword = case when excluded.search_keyword != '' then excluded.search_keyword else virtual_media.search_keyword end,
			cover_url = case when excluded.cover_url != '' then excluded.cover_url else virtual_media.cover_url end,
			preferred_format = case when excluded.preferred_format != '' then excluded.preferred_format else virtual_media.preferred_format end,
			bitrate = case when excluded.bitrate > 0 then excluded.bitrate else virtual_media.bitrate end,
			updated_at = excluded.updated_at
	`,
		vm.MediaFileID, vm.Provider, vm.ExternalID, vm.SearchKeyword, vm.CoverURL,
		vm.PreferredFormat, vm.BitRate, vm.CachedSize, vm.CachedAt, vm.LastPlayedAt,
		vm.PromotionStatus, vm.PromotedToID, vm.PromotedAt, vm.CreatedAt, vm.UpdatedAt,
	)
	_, err := r.executeSQL(sql)
	return err
}

func (r *virtualMediaRepository) Delete(mediaFileID string) error {
	del := Delete(r.tableName).Where(Eq{"media_file_id": mediaFileID})
	_, err := r.executeSQL(del)
	return err
}

func (r *virtualMediaRepository) UpdateCacheState(mediaFileID string, size int64, cachedAt *time.Time) error {
	upd := Update(r.tableName).
		Set("cached_size", size).
		Set("cached_at", cachedAt).
		Set("updated_at", time.Now()).
		Where(Eq{"media_file_id": mediaFileID})
	_, err := r.executeSQL(upd)
	return err
}

func (r *virtualMediaRepository) MarkPlayed(mediaFileID string, at time.Time) error {
	upd := Update(r.tableName).
		Set("last_played_at", at).
		Set("updated_at", time.Now()).
		Where(Eq{"media_file_id": mediaFileID})
	_, err := r.executeSQL(upd)
	return err
}

func (r *virtualMediaRepository) SetPromotionStatus(mediaFileID string, status string, promotedToID string) error {
	now := time.Now()
	upd := Update(r.tableName).
		Set("promotion_status", status).
		Set("promoted_to_id", promotedToID).
		Set("updated_at", now).
		Where(Eq{"media_file_id": mediaFileID})
	if status == model.PromotionStatusPromoted {
		upd = upd.Set("promoted_at", now)
	}
	_, err := r.executeSQL(upd)
	return err
}

func (r *virtualMediaRepository) GetAll() (model.VirtualMedias, error) {
	sel := r.newSelect().Columns("*").OrderBy("created_at desc")
	var res model.VirtualMedias
	err := r.queryAll(sel, &res)
	return res, err
}

func (r *virtualMediaRepository) ListPromotionCandidates(minPlays int, limit int) (model.VirtualMediaCandidates, error) {
	if limit <= 0 {
		limit = 50
	}
	sel := Select(
		"vm.media_file_id",
		"vm.provider",
		"vm.external_id",
		"mf.title",
		"mf.artist",
		"mf.album",
		"mf.album_artist",
		"mf.suffix",
		"mf.bit_rate",
		"mf.duration",
		"vm.cached_size",
		"vm.cached_at",
		"vm.last_played_at",
		"coalesce((select sum(a.play_count) from annotation a where a.item_type = 'media_file' and a.item_id = vm.media_file_id), 0) as total_play_count",
		"coalesce((select sum(case when a.starred then 1 else 0 end) from annotation a where a.item_type = 'media_file' and a.item_id = vm.media_file_id), 0) as starred_count",
		"coalesce((select count(distinct pt.playlist_id) from playlist_tracks pt where pt.media_file_id = vm.media_file_id), 0) as playlist_count",
		"vm.promotion_status",
	).
		From("virtual_media vm").
		Join("media_file mf on mf.id = vm.media_file_id").
		Where(Eq{"vm.promotion_status": model.PromotionStatusNone}).
		Where(Eq{"mf.missing": false})

	if minPlays > 0 {
		sel = sel.Where("coalesce((select sum(a.play_count) from annotation a where a.item_type = 'media_file' and a.item_id = vm.media_file_id), 0) >= ?", minPlays)
	}
	sel = sel.
		OrderBy("total_play_count desc, playlist_count desc, starred_count desc, vm.cached_size desc, vm.updated_at desc").
		Limit(uint64(limit))

	var res model.VirtualMediaCandidates
	err := r.queryAll(sel, &res)
	return res, err
}

const unreferencedClause = `
	not exists (select 1 from playlist_tracks pt where pt.media_file_id = virtual_media.media_file_id)
	and not exists (select 1 from annotation a where a.item_type = 'media_file' and a.item_id = virtual_media.media_file_id and a.starred = 1)
`

func (r *virtualMediaRepository) ListUnreferenced(olderThan *time.Time) (model.VirtualMedias, error) {
	sel := r.newSelect().Columns("*").
		Where(NotEq{"promotion_status": model.PromotionStatusPromoted}).
		Where(unreferencedClause)
	if olderThan != nil {
		sel = sel.Where("(coalesce(last_played_at, cached_at, updated_at) <= ?)", *olderThan)
	}
	var res model.VirtualMedias
	err := r.queryAll(sel, &res)
	return res, err
}

func (r *virtualMediaRepository) ListUnusedTracks(olderThan *time.Time) (model.VirtualMedias, error) {
	sel := r.newSelect().Columns("*").
		Where(NotEq{"promotion_status": model.PromotionStatusPromoted}).
		Where(unreferencedClause).
		Where("coalesce((select sum(a.play_count) from annotation a where a.item_type = 'media_file' and a.item_id = virtual_media.media_file_id), 0) = 0")
	if olderThan != nil {
		sel = sel.Where("(coalesce(last_played_at, cached_at, updated_at) <= ?)", *olderThan)
	}
	var res model.VirtualMedias
	err := r.queryAll(sel, &res)
	return res, err
}

func (r *virtualMediaRepository) Stats() (*model.VirtualStats, error) {
	sel := Select(
		"coalesce(sum(case when promotion_status != 'promoted' then 1 else 0 end), 0) as total_tracks",
		"coalesce(sum(case when promotion_status != 'promoted' and not ("+unreferencedClause+") then 1 else 0 end), 0) as referenced_tracks",
		"coalesce(sum(case when promotion_status != 'promoted' and cached_size > 0 then 1 else 0 end), 0) as cached_tracks",
		"coalesce(sum(case when promotion_status != 'promoted' and cached_size > 0 then cached_size else 0 end), 0) as cached_bytes",
		"coalesce(sum(case when promotion_status != 'promoted' and cached_size > 0 and ("+unreferencedClause+") then 1 else 0 end), 0) as unreferenced_cached",
		"coalesce(sum(case when promotion_status != 'promoted' and cached_size > 0 and ("+unreferencedClause+") then cached_size else 0 end), 0) as unreferenced_bytes",
		"coalesce(sum(case when promotion_status != 'promoted' and ("+unreferencedClause+") and coalesce((select sum(a.play_count) from annotation a where a.item_type = 'media_file' and a.item_id = virtual_media.media_file_id), 0) = 0 then 1 else 0 end), 0) as unused_tracks",
		"coalesce(sum(case when promotion_status = 'promoted' then 1 else 0 end), 0) as promoted_tracks",
		"coalesce(sum(case when promotion_status = 'none' and coalesce((select sum(a.play_count) from annotation a where a.item_type = 'media_file' and a.item_id = virtual_media.media_file_id), 0) > 0 then 1 else 0 end), 0) as promotion_candidates",
	).From(r.tableName)
	var stats model.VirtualStats
	err := r.queryOne(sel, &stats)
	return &stats, err
}
