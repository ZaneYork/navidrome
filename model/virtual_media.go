package model

import "time"

const (
	PromotionStatusNone      = "none"
	PromotionStatusDismissed = "dismissed"
	PromotionStatusPromoted  = "promoted"
)

type VirtualMedia struct {
	MediaFileID     string     `structs:"media_file_id" json:"mediaFileId"`
	Provider        string     `structs:"provider" json:"provider"`
	ExternalID      string     `structs:"external_id" json:"externalId"`
	SearchKeyword   string     `structs:"search_keyword" json:"searchKeyword"`
	CoverURL        string     `structs:"cover_url" json:"coverUrl"`
	PreferredFormat string     `structs:"preferred_format" json:"preferredFormat"`
	BitRate         int        `structs:"bitrate" json:"bitRate"`
	CachedSize      int64      `structs:"cached_size" json:"cachedSize"`
	CachedAt        *time.Time `structs:"cached_at" json:"cachedAt,omitempty"`
	LastPlayedAt    *time.Time `structs:"last_played_at" json:"lastPlayedAt,omitempty"`
	PromotionStatus string     `structs:"promotion_status" json:"promotionStatus"`
	PromotedToID    string     `structs:"promoted_to_id" json:"promotedToId,omitempty"`
	PromotedAt      *time.Time `structs:"promoted_at" json:"promotedAt,omitempty"`
	CreatedAt       time.Time  `structs:"created_at" json:"createdAt"`
	UpdatedAt       time.Time  `structs:"updated_at" json:"updatedAt"`
}

type VirtualMedias []VirtualMedia

type VirtualMediaCandidate struct {
	MediaFileID     string     `json:"mediaFileId"`
	Provider        string     `json:"provider"`
	ExternalID      string     `json:"externalId"`
	Title           string     `json:"title"`
	Artist          string     `json:"artist"`
	Album           string     `json:"album"`
	AlbumArtist     string     `json:"albumArtist"`
	Suffix          string     `json:"suffix"`
	BitRate         int        `json:"bitRate"`
	Duration        float32    `json:"duration"`
	CachedSize      int64      `json:"cachedSize"`
	CachedAt        *time.Time `json:"cachedAt,omitempty"`
	LastPlayedAt    *time.Time `json:"lastPlayedAt,omitempty"`
	TotalPlayCount  int64      `json:"totalPlayCount"`
	StarredCount    int64      `json:"starredCount"`
	PlaylistCount   int64      `json:"playlistCount"`
	PromotionStatus string     `json:"promotionStatus"`
}

type VirtualMediaCandidates []VirtualMediaCandidate

type VirtualStats struct {
	TotalTracks         int64 `json:"totalTracks"`
	ReferencedTracks    int64 `json:"referencedTracks"`
	CachedTracks        int64 `json:"cachedTracks"`
	CachedBytes         int64 `json:"cachedBytes"`
	UnreferencedCached  int64 `json:"unreferencedCached"`
	UnreferencedBytes   int64 `json:"unreferencedBytes"`
	UnusedTracks        int64 `json:"unusedTracks"`
	PromotedTracks      int64 `json:"promotedTracks"`
	PromotionCandidates int64 `json:"promotionCandidates"`
}

type VirtualMediaRepository interface {
	Get(mediaFileID string) (*VirtualMedia, error)
	GetByExternal(provider, externalID string) (*VirtualMedia, error)
	Put(vm *VirtualMedia) error
	Delete(mediaFileID string) error
	UpdateCacheState(mediaFileID string, size int64, cachedAt *time.Time) error
	MarkPlayed(mediaFileID string, at time.Time) error
	SetPromotionStatus(mediaFileID string, status string, promotedToID string) error
	GetAll() (VirtualMedias, error)
	ListPromotionCandidates(minPlays int, limit int) (VirtualMediaCandidates, error)
	ListUnreferenced(olderThan *time.Time) (VirtualMedias, error)
	ListUnusedTracks(olderThan *time.Time) (VirtualMedias, error)
	Stats() (*VirtualStats, error)
}
