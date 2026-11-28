package virtual

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/ffmpeg"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/id"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/utils/str"
	"golang.org/x/sync/singleflight"
)

type Preparer interface {
	EnsureCached(ctx context.Context, mf *model.MediaFile) error
}

type Service interface {
	Preparer
	Enabled() bool
	EnsureLibrary(ctx context.Context) (*model.Library, error)
	VirtualLibraryID(ctx context.Context) (int, bool)
	SearchIfNeeded(ctx context.Context, query string, offset int, localSongs model.MediaFiles, limit int, force bool) (model.MediaFiles, bool, error)
	FetchCover(ctx context.Context, mediaFileID string) (io.ReadCloser, error)

	// M4 Maintenance & Promotion
	Stats(ctx context.Context) (*model.VirtualStats, error)
	CleanCache(ctx context.Context, scope string, olderThanDays int) (*CleanResult, error)
	CleanUnusedTracks(ctx context.Context, olderThanDays int) (*CleanResult, error)
	ListPromotionCandidates(ctx context.Context, minPlays int, limit int) (model.VirtualMediaCandidates, error)
	DismissPromotion(ctx context.Context, mediaFileID string) error
	ApprovePromotions(ctx context.Context, req PromoteRequest) ([]PromoteResult, error)
}

type service struct {
	ds      model.DataStore
	scanner model.Scanner
	ffmpeg  ffmpeg.FFmpeg
	client  Client
	trigger *SearchTrigger
	dlGroup singleflight.Group

	libMu       sync.Mutex
	cachedLibID int
}

func New(ds model.DataStore, scanner model.Scanner, ffm ffmpeg.FFmpeg) Service {
	client := NewClient(
		func() string { return conf.Server.Virtual.ProviderURL },
		func() string { return conf.Server.Virtual.AuthToken },
		func() time.Duration { return conf.Server.Virtual.SearchTimeout },
		func() time.Duration { return conf.Server.Virtual.StreamTimeout },
	)
	return NewWithClient(ds, scanner, ffm, client)
}

func NewPreparer(ds model.DataStore, ffm ffmpeg.FFmpeg) Preparer {
	return New(ds, nil, ffm)
}

func NewWithClient(ds model.DataStore, scanner model.Scanner, ffm ffmpeg.FFmpeg, client Client) Service {
	return &service{
		ds:      ds,
		scanner: scanner,
		ffmpeg:  ffm,
		client:  client,
		trigger: NewSearchTrigger(
			func() time.Duration { return conf.Server.Virtual.RepeatSearchMinGap },
			func() time.Duration { return conf.Server.Virtual.RepeatSearchMaxWindow },
		),
	}
}

func (s *service) Enabled() bool {
	return conf.Server.Virtual.Enabled && strings.TrimSpace(conf.Server.Virtual.ProviderURL) != ""
}

func (s *service) VirtualLibraryID(ctx context.Context) (int, bool) {
	s.libMu.Lock()
	cached := s.cachedLibID
	s.libMu.Unlock()
	if cached > 0 {
		return cached, true
	}
	libs, err := s.ds.Library(ctx).GetAll()
	if err != nil {
		return 0, false
	}
	for _, lib := range libs {
		if lib.IsVirtual() {
			s.libMu.Lock()
			s.cachedLibID = lib.ID
			s.libMu.Unlock()
			return lib.ID, true
		}
	}
	return 0, false
}

func (s *service) EnsureLibrary(ctx context.Context) (*model.Library, error) {
	s.libMu.Lock()
	defer s.libMu.Unlock()

	libs, err := s.ds.Library(ctx).GetAll()
	if err != nil {
		return nil, fmt.Errorf("listing libraries: %w", err)
	}
	for i := range libs {
		if libs[i].IsVirtual() {
			s.cachedLibID = libs[i].ID
			if libs[i].Path != "" {
				_ = os.MkdirAll(libs[i].Path, 0o755)
			}
			return &libs[i], nil
		}
	}

	cacheDir := strings.TrimSpace(conf.Server.Virtual.CacheDir)
	if cacheDir == "" {
		cacheDir = filepath.Join(conf.Server.DataFolder.String(), "virtual-cache")
	}
	absCacheDir, err := filepath.Abs(cacheDir)
	if err != nil {
		return nil, fmt.Errorf("resolving virtual cache dir: %w", err)
	}
	if err := os.MkdirAll(absCacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("creating virtual cache dir: %w", err)
	}

	lib := model.Library{
		Name:            cmp.Or(strings.TrimSpace(conf.Server.Virtual.LibraryName), "Online Virtual"),
		Path:            absCacheDir,
		RemotePath:      model.VirtualLibraryScheme + "online",
		DefaultNewUsers: true,
	}
	if err := s.ds.Library(ctx).Put(&lib); err != nil {
		return nil, fmt.Errorf("creating virtual library: %w", err)
	}
	s.cachedLibID = lib.ID
	log.Info(ctx, "Created virtual library", "id", lib.ID, "name", lib.Name, "cacheDir", lib.Path)
	return &lib, nil
}

func (s *service) SearchIfNeeded(ctx context.Context, query string, offset int, localSongs model.MediaFiles, limit int, force bool) (model.MediaFiles, bool, error) {
	if !s.Enabled() || offset > 0 {
		return localSongs, false, nil
	}
	cleanQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), "*"))
	if cleanQuery == "" || cleanQuery == `""` {
		return localSongs, false, nil
	}
	userID := "anonymous"
	if user, ok := request.UserFrom(ctx); ok && user.ID != "" {
		userID = user.ID
	}

	var activate, forced bool
	if force {
		activate = true
		forced = true
		s.trigger.ClearQueryState(userID, cleanQuery)
	} else {
		activate, forced = s.trigger.ShouldActivate(userID, cleanQuery, offset, len(localSongs))
	}
	if !activate {
		return localSongs, false, nil
	}

	fetchSize := cmp.Or(conf.Server.Virtual.SearchResultLimit, 20)

	tracks, err := s.client.Search(ctx, cleanQuery, conf.Server.Virtual.Platform, 1, fetchSize)
	if err != nil {
		log.Warn(ctx, "Virtual provider search failed, falling back to local results", "query", cleanQuery, err)
		return localSongs, false, nil
	}
	if len(tracks) == 0 {
		s.trigger.RecordEmptyResult(userID, cleanQuery)
		return localSongs, false, nil
	}
	if limit > 0 && len(tracks) > limit {
		tracks = tracks[:limit]
	}

	lib, err := s.EnsureLibrary(ctx)
	if err != nil {
		log.Warn(ctx, "Failed to ensure virtual library, falling back to local results", err)
		return localSongs, false, nil
	}

	materialized, err := s.materializeTracks(ctx, lib, tracks, cleanQuery)
	if err != nil {
		log.Warn(ctx, "Failed to materialize virtual tracks", "query", cleanQuery, err)
		return localSongs, false, nil
	}

	if forced {
		merged := mergeMediaFiles(materialized, localSongs, limit)
		return merged, true, nil
	}
	if limit > 0 && len(materialized) > limit {
		materialized = materialized[:limit]
	}
	return materialized, true, nil
}

func mergeMediaFiles(primary, secondary model.MediaFiles, limit int) model.MediaFiles {
	out := make(model.MediaFiles, 0, len(primary)+len(secondary))
	seen := make(map[string]struct{}, len(primary)+len(secondary))
	for _, list := range []model.MediaFiles{primary, secondary} {
		for _, mf := range list {
			if _, ok := seen[mf.ID]; ok {
				continue
			}
			seen[mf.ID] = struct{}{}
			out = append(out, mf)
			if limit > 0 && len(out) >= limit {
				return out
			}
		}
	}
	return out
}

func (s *service) materializeTracks(ctx context.Context, lib *model.Library, tracks []ProviderTrack, keyword string) (model.MediaFiles, error) {
	result := make(model.MediaFiles, 0, len(tracks))
	defaultFmt := cmp.Or(strings.ToLower(strings.TrimSpace(conf.Server.Virtual.DefaultFormat)), "mp3")

	err := s.ds.WithTx(func(tx model.DataStore) error {
		for _, track := range tracks {
			provider := cmp.Or(strings.TrimSpace(track.Provider), strings.TrimSpace(conf.Server.Virtual.Platform), "kuwo")
			extID := strings.TrimSpace(track.ExternalID)
			title := strings.TrimSpace(track.Title)
			if extID == "" || title == "" {
				continue
			}

			mfID := id.NewHash("virtual-track", provider, extID)

			// If this track was already promoted into a real library, return the real track instead.
			if existingVM, err := tx.VirtualMedia(ctx).Get(mfID); err == nil && existingVM.PromotionStatus == model.PromotionStatusPromoted && existingVM.PromotedToID != "" {
				if promotedMF, err := tx.MediaFile(ctx).Get(existingVM.PromotedToID); err == nil {
					result = append(result, *promotedMF)
					continue
				}
			}

			artistName := cmp.Or(strings.TrimSpace(track.Artist), "Unknown Artist")
			albumName := cmp.Or(strings.TrimSpace(track.Album), title, "Singles")
			ext := cmp.Or(strings.ToLower(strings.TrimSpace(track.Format)), defaultFmt, "mp3")

			artistID := id.NewHash("virtual-artist", artistName)
			albumID := id.NewHash("virtual-album", strconv.Itoa(lib.ID), artistName, albumName)
			relPath := filepath.ToSlash(filepath.Join(sanitizeSegment(provider), sanitizeSegment(extID)+"."+sanitizeSegment(ext)))

			var existingSize int64
			existingSuffix := ext
			existingPath := relPath
			existingBitRate := track.BitRate
			existingDuration := track.Duration
			if existingMF, err := tx.MediaFile(ctx).Get(mfID); err == nil {
				if existingMF.Size > 0 {
					existingSize = existingMF.Size
					existingSuffix = existingMF.Suffix
					existingPath = existingMF.Path
				}
				if existingMF.BitRate > 0 && existingBitRate == 0 {
					existingBitRate = existingMF.BitRate
				}
				if existingMF.Duration > 0 && existingDuration == 0 {
					existingDuration = existingMF.Duration
				}
			}

			artistObj := model.Artist{
				ID:              artistID,
				Name:            artistName,
				OrderArtistName: str.SanitizeFieldForSortingNoArticle(artistName),
			}
			if err := tx.Artist(ctx).Put(&artistObj); err != nil {
				return fmt.Errorf("upserting virtual artist: %w", err)
			}
			if err := tx.Library(ctx).AddArtist(lib.ID, artistID); err != nil {
				return fmt.Errorf("linking virtual artist to library: %w", err)
			}

			albumOrderName := str.SanitizeFieldForSortingNoArticle(albumName)
			artistOrderName := str.SanitizeFieldForSortingNoArticle(artistName)
			participants := model.Participants{
				model.RoleArtist: model.ParticipantList{
					{Artist: artistObj},
				},
				model.RoleAlbumArtist: model.ParticipantList{
					{Artist: artistObj},
				},
			}

			albumObj := model.Album{
				ID:                   albumID,
				LibraryID:            lib.ID,
				Name:                 albumName,
				AlbumArtistID:        artistID,
				AlbumArtist:          artistName,
				OrderAlbumName:       albumOrderName,
				OrderAlbumArtistName: artistOrderName,
				SongCount:            1,
				Duration:             existingDuration,
				Size:                 existingSize,
				FolderIDs:            []string{},
				Discs:                model.Discs{},
				Tags:                 model.Tags{},
				Participants:         participants,
			}
			if existingAl, err := tx.Album(ctx).Get(albumID); err == nil {
				if existingAl.SongCount > 1 {
					albumObj.SongCount = existingAl.SongCount
				}
				if existingAl.Duration > 0 {
					albumObj.Duration = existingAl.Duration
				}
				if existingAl.Size > 0 {
					albumObj.Size = existingAl.Size
				}
			}
			if err := tx.Album(ctx).Put(&albumObj); err != nil {
				return fmt.Errorf("upserting virtual album: %w", err)
			}

			now := time.Now()
			mfObj := model.MediaFile{
				ID:                   mfID,
				PID:                  mfID,
				LibraryID:            lib.ID,
				LibraryPath:          lib.Path,
				LibraryName:          lib.Name,
				Path:                 existingPath,
				Title:                title,
				Album:                albumName,
				Artist:               artistName,
				ArtistID:             artistID,
				AlbumArtist:          artistName,
				AlbumArtistID:        artistID,
				AlbumID:              albumID,
				HasCoverArt:          track.CoverURL != "",
				Size:                 existingSize,
				Suffix:               existingSuffix,
				Codec:                existingSuffix,
				Duration:             existingDuration,
				BitRate:              existingBitRate,
				Channels:             2,
				OrderTitle:           str.SanitizeFieldForSortingNoArticle(title),
				OrderAlbumName:       albumOrderName,
				OrderArtistName:      artistOrderName,
				OrderAlbumArtistName: artistOrderName,
				Lyrics:               "[]",
				Tags:                 model.Tags{},
				Participants:         participants,
				BirthTime:            now,
				CreatedAt:            now,
				UpdatedAt:            now,
			}
			if err := tx.MediaFile(ctx).Put(&mfObj); err != nil {
				return fmt.Errorf("upserting virtual media file: %w", err)
			}

			vmObj := model.VirtualMedia{
				MediaFileID:     mfID,
				Provider:        provider,
				ExternalID:      extID,
				SearchKeyword:   cmp.Or(strings.TrimSpace(track.SearchKeyword), strings.TrimSpace(keyword)),
				CoverURL:        strings.TrimSpace(track.CoverURL),
				PreferredFormat: existingSuffix,
				BitRate:         existingBitRate,
			}
			if err := tx.VirtualMedia(ctx).Put(&vmObj); err != nil {
				return fmt.Errorf("upserting virtual media metadata: %w", err)
			}
			result = append(result, mfObj)
		}
		return nil
	}, "virtual.materialize")
	if err != nil {
		return nil, err
	}

	_ = s.ds.Library(ctx).RefreshStats(lib.ID)
	return result, nil
}

func (s *service) EnsureCached(ctx context.Context, mf *model.MediaFile) error {
	if !s.Enabled() || mf == nil {
		return nil
	}
	vlibID, ok := s.VirtualLibraryID(ctx)
	if ok && mf.LibraryID != vlibID {
		return nil
	}

	vm, err := s.ds.VirtualMedia(ctx).Get(mf.ID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return nil
		}
		return err
	}
	if vm.PromotionStatus == model.PromotionStatusPromoted {
		return nil
	}

	if mf.LibraryPath == "" {
		lib, err := s.EnsureLibrary(ctx)
		if err != nil {
			return err
		}
		mf.LibraryPath = lib.Path
		mf.LibraryName = lib.Name
	}

	absPath := mf.AbsolutePath()
	if info, statErr := os.Stat(absPath); statErr == nil && info.Size() > 0 {
		_ = s.ds.VirtualMedia(ctx).MarkPlayed(mf.ID, time.Now())
		return nil
	}

	v, err, _ := s.dlGroup.Do(mf.ID, func() (any, error) {
		// Re-check inside singleflight in case another goroutine just completed the download.
		if info, statErr := os.Stat(absPath); statErr == nil && info.Size() > 0 {
			now := time.Now()
			_ = s.ds.VirtualMedia(ctx).MarkPlayed(mf.ID, now)
			return &DownloadedStream{Format: mf.Suffix, BitRate: mf.BitRate, Duration: mf.Duration, Size: info.Size()}, nil
		}

		reqFmt := cmp.Or(strings.ToLower(strings.TrimSpace(conf.Server.Virtual.DefaultFormat)), vm.PreferredFormat, "mp3")
		dl, err := s.client.DownloadStream(ctx, vm.Provider, vm.ExternalID, vm.SearchKeyword, reqFmt, absPath)
		if err != nil {
			return nil, err
		}

		finalPath := absPath
		finalRelPath := mf.Path
		finalSuffix := mf.Suffix
		if dl.Format != "" && !strings.EqualFold(dl.Format, mf.Suffix) {
			finalSuffix = dl.Format
			finalRelPath = strings.TrimSuffix(mf.Path, filepath.Ext(mf.Path)) + "." + dl.Format
			candidateAbs := filepath.Join(mf.LibraryPath, finalRelPath)
			if renameErr := os.Rename(absPath, candidateAbs); renameErr == nil {
				finalPath = candidateAbs
			}
		}

		info, statErr := os.Stat(finalPath)
		finalSize := dl.Size
		if statErr == nil {
			finalSize = info.Size()
		}

		now := time.Now()
		mf.Path = filepath.ToSlash(finalRelPath)
		mf.Suffix = finalSuffix
		mf.Codec = finalSuffix
		mf.Size = finalSize
		if dl.BitRate > 0 {
			mf.BitRate = dl.BitRate
		}
		if dl.Duration > 0 {
			mf.Duration = dl.Duration
		}
		mf.UpdatedAt = now

		if err := s.ds.MediaFile(ctx).Put(mf); err != nil {
			return nil, fmt.Errorf("updating cached virtual media_file: %w", err)
		}
		if err := s.ds.VirtualMedia(ctx).UpdateCacheState(mf.ID, finalSize, &now); err != nil {
			return nil, fmt.Errorf("updating virtual cache state: %w", err)
		}
		_ = s.ds.VirtualMedia(ctx).MarkPlayed(mf.ID, now)
		return dl, nil
	})
	if err != nil {
		return err
	}

	if dl, ok := v.(*DownloadedStream); ok && dl != nil {
		// Ensure caller's MediaFile struct reflects the latest cached path/properties.
		if refreshed, getErr := s.ds.MediaFile(ctx).Get(mf.ID); getErr == nil {
			*mf = *refreshed
		}
	}
	return nil
}

func (s *service) FetchCover(ctx context.Context, mediaFileID string) (io.ReadCloser, error) {
	if !s.Enabled() {
		return nil, model.ErrNotFound
	}
	vm, err := s.ds.VirtualMedia(ctx).Get(mediaFileID)
	if err != nil {
		return nil, err
	}
	if vm.CoverURL == "" {
		return nil, model.ErrNotFound
	}
	return s.client.FetchCover(ctx, vm.Provider, vm.ExternalID, vm.CoverURL)
}

func sanitizeSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteByte('_')
		case r < 32:
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), ". ")
	if out == "" || out == "." || out == ".." {
		return "unknown"
	}
	return out
}
