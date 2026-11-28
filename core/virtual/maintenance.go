package virtual

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/Masterminds/squirrel"
	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
)

type CleanResult struct {
	Scope        string `json:"scope"`
	RemovedFiles int    `json:"removedFiles"`
	RemovedRows  int    `json:"removedRows"`
	FreedBytes   int64  `json:"freedBytes"`
}

type MetadataOverride struct {
	Title       string `json:"title,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	AlbumArtist string `json:"albumArtist,omitempty"`
}

type PromoteRequest struct {
	MediaFileIDs    []string                    `json:"mediaFileIds"`
	TargetLibraryID int                         `json:"targetLibraryId,omitempty"`
	Quality         string                      `json:"quality,omitempty"`
	PathTemplate    string                      `json:"pathTemplate,omitempty"`
	Overrides       map[string]MetadataOverride `json:"overrides,omitempty"`
}

type PromoteResult struct {
	OldMediaFileID string `json:"oldMediaFileId"`
	NewMediaFileID string `json:"newMediaFileId,omitempty"`
	TargetPath     string `json:"targetPath,omitempty"`
	Format         string `json:"format,omitempty"`
	Status         string `json:"status"`
	Error          string `json:"error,omitempty"`
}

func (s *service) Stats(ctx context.Context) (*model.VirtualStats, error) {
	return s.ds.VirtualMedia(ctx).Stats()
}

func (s *service) CleanCache(ctx context.Context, scope string, olderThanDays int) (*CleanResult, error) {
	if scope == "" {
		scope = "unreferenced"
	}
	if scope != "unreferenced" && scope != "all" {
		return nil, fmt.Errorf("%w: invalid cache cleanup scope %q (expected 'unreferenced' or 'all')", model.ErrValidation, scope)
	}

	var olderThan *time.Time
	if olderThanDays > 0 {
		t := time.Now().AddDate(0, 0, -olderThanDays)
		olderThan = &t
	}

	var targets model.VirtualMedias
	var err error
	if scope == "all" {
		targets, err = s.ds.VirtualMedia(ctx).GetAll()
	} else {
		targets, err = s.ds.VirtualMedia(ctx).ListUnreferenced(olderThan)
	}
	if err != nil {
		return nil, err
	}

	lib, libErr := s.getVirtualLibrary(ctx)
	res := &CleanResult{Scope: scope}
	for _, vm := range targets {
		if vm.PromotionStatus == model.PromotionStatusPromoted {
			continue
		}
		if scope == "all" && olderThan != nil {
			refTime := vm.UpdatedAt
			if vm.LastPlayedAt != nil {
				refTime = *vm.LastPlayedAt
			} else if vm.CachedAt != nil {
				refTime = *vm.CachedAt
			}
			if refTime.After(*olderThan) {
				continue
			}
		}

		mf, err := s.ds.MediaFile(ctx).Get(vm.MediaFileID)
		if err != nil && !errors.Is(err, model.ErrNotFound) {
			return nil, err
		}

		var freed int64
		if mf != nil && libErr == nil && lib != nil && mf.Path != "" {
			if absPath, ok := safeJoinInside(lib.Path, mf.Path); ok {
				if info, statErr := os.Stat(absPath); statErr == nil && !info.IsDir() {
					freed = info.Size()
					if rmErr := os.Remove(absPath); rmErr == nil {
						res.RemovedFiles++
						res.FreedBytes += freed
					} else if !errors.Is(rmErr, os.ErrNotExist) {
						return nil, fmt.Errorf("removing cached file %s: %w", absPath, rmErr)
					}
				}
			}
		}
		if vm.CachedSize > 0 || vm.CachedAt != nil {
			if err := s.ds.VirtualMedia(ctx).UpdateCacheState(vm.MediaFileID, 0, nil); err != nil {
				return nil, err
			}
		}
		if mf != nil && mf.Size > 0 {
			mf.Size = 0
			_ = s.ds.MediaFile(ctx).Put(mf)
		}
	}
	if libErr == nil && lib != nil {
		_ = s.ds.Library(ctx).RefreshStats(lib.ID)
	}
	return res, nil
}

func (s *service) CleanUnusedTracks(ctx context.Context, olderThanDays int) (*CleanResult, error) {
	var olderThan *time.Time
	if olderThanDays > 0 {
		t := time.Now().AddDate(0, 0, -olderThanDays)
		olderThan = &t
	}
	targets, err := s.ds.VirtualMedia(ctx).ListUnusedTracks(olderThan)
	if err != nil {
		return nil, err
	}

	lib, libErr := s.getVirtualLibrary(ctx)
	res := &CleanResult{Scope: "unused"}

	for _, vm := range targets {
		if mf, err := s.ds.MediaFile(ctx).Get(vm.MediaFileID); err == nil && mf != nil {
			if libErr == nil && lib != nil && mf.Path != "" {
				if absPath, ok := safeJoinInside(lib.Path, mf.Path); ok {
					if info, statErr := os.Stat(absPath); statErr == nil && !info.IsDir() {
						if rmErr := os.Remove(absPath); rmErr == nil {
							res.RemovedFiles++
							res.FreedBytes += info.Size()
						} else if !errors.Is(rmErr, os.ErrNotExist) {
							return nil, fmt.Errorf("removing cached file %s: %w", absPath, rmErr)
						}
					}
				}
			}
			if delErr := s.ds.MediaFile(ctx).Delete(vm.MediaFileID); delErr != nil {
				return nil, delErr
			}
		}
		if delErr := s.ds.VirtualMedia(ctx).Delete(vm.MediaFileID); delErr != nil {
			return nil, delErr
		}
		res.RemovedRows++
	}

	if res.RemovedRows > 0 && libErr == nil && lib != nil {
		_ = s.ds.GC(ctx, lib.ID)
	}
	if libErr == nil && lib != nil {
		_ = s.ds.Library(ctx).RefreshStats(lib.ID)
	}
	return res, nil
}

func (s *service) ListPromotionCandidates(ctx context.Context, minPlays int, limit int) (model.VirtualMediaCandidates, error) {
	return s.ds.VirtualMedia(ctx).ListPromotionCandidates(minPlays, limit)
}

func (s *service) DismissPromotion(ctx context.Context, mediaFileID string) error {
	if _, err := s.ds.VirtualMedia(ctx).Get(mediaFileID); err != nil {
		return err
	}
	return s.ds.VirtualMedia(ctx).SetPromotionStatus(mediaFileID, model.PromotionStatusDismissed, "")
}

func (s *service) ApprovePromotions(ctx context.Context, req PromoteRequest) ([]PromoteResult, error) {
	if len(req.MediaFileIDs) == 0 {
		return nil, fmt.Errorf("%w: mediaFileIds cannot be empty", model.ErrValidation)
	}
	targetLibID := cmp.Or(req.TargetLibraryID, conf.Server.Virtual.DefaultTargetLibraryID, model.DefaultLibraryID)
	targetLib, err := s.ds.Library(ctx).Get(targetLibID)
	if err != nil {
		return nil, fmt.Errorf("loading target library %d: %w", targetLibID, err)
	}
	if targetLib.IsVirtual() {
		return nil, fmt.Errorf("%w: target library %d cannot be virtual", model.ErrValidation, targetLibID)
	}

	quality := cmp.Or(strings.ToLower(strings.TrimSpace(req.Quality)), "upgrade_flac")
	if quality != "upgrade_flac" && quality != "keep" {
		return nil, fmt.Errorf("%w: invalid promotion quality %q (expected 'upgrade_flac' or 'keep')", model.ErrValidation, quality)
	}

	tplText := cmp.Or(strings.TrimSpace(req.PathTemplate), conf.Server.Virtual.PathTemplate, "{{.AlbumArtist}}/{{.Album}}/{{.Title}}.{{.Ext}}")
	tpl, err := template.New("promotePath").Parse(tplText)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid pathTemplate: %v", model.ErrValidation, err)
	}

	vlib, vlibErr := s.getVirtualLibrary(ctx)
	results := make([]PromoteResult, 0, len(req.MediaFileIDs))
	for _, mfID := range req.MediaFileIDs {
		res := s.promoteOne(ctx, mfID, targetLib, vlib, vlibErr == nil, quality, tpl, req.Overrides[mfID])
		results = append(results, res)
	}
	return results, nil
}

func (s *service) promoteOne(
	ctx context.Context,
	oldID string,
	targetLib *model.Library,
	vlib *model.Library,
	hasVLib bool,
	quality string,
	tpl *template.Template,
	override MetadataOverride,
) PromoteResult {
	res := PromoteResult{OldMediaFileID: oldID, Status: "failed"}

	oldMF, err := s.ds.MediaFile(ctx).Get(oldID)
	if err != nil {
		res.Error = fmt.Sprintf("loading media_file: %v", err)
		return res
	}
	vm, err := s.ds.VirtualMedia(ctx).Get(oldID)
	if err != nil {
		res.Error = fmt.Sprintf("loading virtual_media: %v", err)
		return res
	}
	if vm.PromotionStatus == model.PromotionStatusPromoted && vm.PromotedToID != "" {
		res.NewMediaFileID = vm.PromotedToID
		res.Status = "already_promoted"
		return res
	}

	title := cmp.Or(strings.TrimSpace(override.Title), oldMF.Title)
	artist := cmp.Or(strings.TrimSpace(override.Artist), oldMF.Artist, "Unknown Artist")
	album := cmp.Or(strings.TrimSpace(override.Album), oldMF.Album, "Singles")
	albumArtist := cmp.Or(strings.TrimSpace(override.AlbumArtist), oldMF.AlbumArtist, artist)

	tmpDir, err := os.MkdirTemp("", "navidrome-promote-*")
	if err != nil {
		res.Error = fmt.Sprintf("creating temp dir: %v", err)
		return res
	}
	defer os.RemoveAll(tmpDir)

	var cachedAbs string
	var hasCached bool
	if hasVLib && vlib != nil && oldMF.Path != "" {
		if p, ok := safeJoinInside(vlib.Path, oldMF.Path); ok {
			if info, statErr := os.Stat(p); statErr == nil && !info.IsDir() && info.Size() > 0 {
				cachedAbs = p
				hasCached = true
			}
		}
	}

	srcPath := ""
	srcFormat := cmp.Or(strings.ToLower(oldMF.Suffix), "mp3")
	if quality == "upgrade_flac" || !hasCached {
		reqFmt := cmp.Or(strings.ToLower(conf.Server.Virtual.PromoteFormat), "flac")
		if quality == "keep" {
			reqFmt = cmp.Or(strings.ToLower(conf.Server.Virtual.DefaultFormat), vm.PreferredFormat, "mp3")
		}
		tmpDL := filepath.Join(tmpDir, "download."+reqFmt)
		dl, dlErr := s.client.DownloadStream(ctx, vm.Provider, vm.ExternalID, vm.SearchKeyword, reqFmt, tmpDL)
		if dlErr == nil {
			srcFormat = cmp.Or(dl.Format, reqFmt)
			if srcFormat != reqFmt {
				renamed := filepath.Join(tmpDir, "download."+srcFormat)
				if os.Rename(tmpDL, renamed) == nil {
					srcPath = renamed
				} else {
					srcPath = tmpDL
				}
			} else {
				srcPath = tmpDL
			}
		} else if hasCached {
			log.Warn(ctx, "Promotion quality upgrade failed, falling back to cached file", "id", oldID, dlErr)
			srcPath = cachedAbs
		} else {
			res.Error = fmt.Sprintf("downloading track for promotion: %v", dlErr)
			return res
		}
	} else {
		srcPath = cachedAbs
	}

	finalSrc := s.remuxWithMetadata(ctx, tmpDir, srcPath, srcFormat, vm, title, artist, album, albumArtist)

	relPath, err := renderPromotionPath(tpl, targetLib.Path, map[string]string{
		"Artist":      sanitizeSegment(artist),
		"AlbumArtist": sanitizeSegment(albumArtist),
		"Album":       sanitizeSegment(album),
		"Title":       sanitizeSegment(title),
		"Ext":         sanitizeSegment(srcFormat),
		"Provider":    sanitizeSegment(vm.Provider),
		"ExternalID":  sanitizeSegment(vm.ExternalID),
	})
	if err != nil {
		res.Error = fmt.Sprintf("rendering target path: %v", err)
		return res
	}
	dstPath := filepath.Join(targetLib.Path, filepath.FromSlash(relPath))
	if err := copyFileAtomic(finalSrc, dstPath); err != nil {
		res.Error = fmt.Sprintf("writing target file: %v", err)
		return res
	}

	if s.scanner == nil {
		_ = os.Remove(dstPath)
		res.Error = "scanner service is unavailable"
		return res
	}
	scanFolder := filepath.ToSlash(filepath.Dir(relPath))
	if _, err := s.scanner.ScanFolders(ctx, false, []model.ScanTarget{{
		LibraryID:  targetLib.ID,
		FolderPath: scanFolder,
	}}); err != nil {
		_ = os.Remove(dstPath)
		res.Error = fmt.Sprintf("scanning promoted file: %v", err)
		return res
	}

	newMF, err := s.findScannedMediaFile(ctx, targetLib.ID, relPath)
	if err != nil {
		_ = os.Remove(dstPath)
		res.Error = fmt.Sprintf("locating promoted media_file in DB: %v", err)
		return res
	}

	err = s.ds.WithTxImmediate(func(tx model.DataStore) error {
		affectedPlaylists, plErr := tx.Playlist(ctx).GetPlaylists(oldID)
		if err := tx.MediaFile(ctx).ReassignReferences(oldID, newMF.ID); err != nil {
			return err
		}
		if plErr == nil {
			for i := range affectedPlaylists {
				if err := tx.Playlist(ctx).Put(&affectedPlaylists[i]); err != nil {
					return err
				}
			}
		}
		if err := tx.MediaFile(ctx).Delete(oldID); err != nil {
			return err
		}
		return tx.VirtualMedia(ctx).SetPromotionStatus(oldID, model.PromotionStatusPromoted, newMF.ID)
	}, "virtual.promote")
	if err != nil {
		_ = os.Remove(dstPath)
		res.Error = fmt.Sprintf("migrating DB references: %v", err)
		return res
	}

	if hasCached {
		if rmErr := os.Remove(cachedAbs); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			log.Warn(ctx, "Failed to delete old virtual cache file after promotion", "path", cachedAbs, rmErr)
		}
		_ = s.ds.VirtualMedia(ctx).UpdateCacheState(oldID, 0, nil)
	}
	if hasVLib && vlib != nil {
		_ = s.ds.Library(ctx).RefreshStats(vlib.ID)
	}

	res.NewMediaFileID = newMF.ID
	res.TargetPath = relPath
	res.Format = srcFormat
	res.Status = "promoted"
	return res
}

func (s *service) remuxWithMetadata(
	ctx context.Context,
	tmpDir, srcPath, format string,
	vm *model.VirtualMedia,
	title, artist, album, albumArtist string,
) string {
	if s.ffmpeg == nil || !s.ffmpeg.IsAvailable() {
		return srcPath
	}
	cmdPath, err := s.ffmpeg.CmdPath()
	if err != nil || cmdPath == "" {
		return srcPath
	}

	var coverPath string
	if vm.CoverURL != "" {
		if rc, err := s.client.FetchCover(ctx, vm.Provider, vm.ExternalID, vm.CoverURL); err == nil {
			tmpCover := filepath.Join(tmpDir, "cover.img")
			if f, createErr := os.Create(tmpCover); createErr == nil {
				n, copyErr := io.Copy(f, io.LimitReader(rc, 10<<20))
				_ = f.Close()
				if copyErr == nil && n > 0 {
					coverPath = tmpCover
				}
			}
			_ = rc.Close()
		}
	}

	taggedPath := filepath.Join(tmpDir, "tagged."+format)
	args := []string{"-y", "-v", "error", "-i", srcPath}
	if coverPath != "" && (format == "mp3" || format == "flac" || format == "m4a") {
		args = append(args, "-i", coverPath, "-map", "0:a", "-map", "1:v", "-c", "copy", "-disposition:v", "attached_pic")
	} else {
		args = append(args, "-map", "0:a", "-c", "copy")
	}
	args = append(args,
		"-metadata", "title="+title,
		"-metadata", "artist="+artist,
		"-metadata", "album="+album,
		"-metadata", "album_artist="+albumArtist,
		taggedPath,
	)

	cmd := exec.CommandContext(ctx, cmdPath, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		log.Warn(ctx, "ffmpeg metadata remux failed during promotion, using original audio", "format", format, "output", string(out), err)
		return srcPath
	}
	if info, err := os.Stat(taggedPath); err != nil || info.Size() == 0 {
		return srcPath
	}
	return taggedPath
}

func (s *service) findScannedMediaFile(ctx context.Context, libraryID int, relPath string) (*model.MediaFile, error) {
	qualified := fmt.Sprintf("%d:%s", libraryID, relPath)
	mfs, err := s.ds.MediaFile(ctx).FindByPaths([]string{qualified})
	if err != nil {
		return nil, err
	}
	for i := range mfs {
		if mfs[i].LibraryID == libraryID {
			return &mfs[i], nil
		}
	}
	mfs, err = s.ds.MediaFile(ctx).GetAll(model.QueryOptions{
		Filters: squirrel.And{
			squirrel.Eq{"media_file.library_id": libraryID},
			squirrel.Eq{"media_file.path": relPath},
		},
		Max: 1,
	})
	if err != nil {
		return nil, err
	}
	if len(mfs) == 0 {
		return nil, model.ErrNotFound
	}
	return &mfs[0], nil
}

func (s *service) getVirtualLibrary(ctx context.Context) (*model.Library, error) {
	libs, err := s.ds.Library(ctx).GetAll()
	if err != nil {
		return nil, err
	}
	for i := range libs {
		if libs[i].IsVirtual() {
			return &libs[i], nil
		}
	}
	return nil, model.ErrNotFound
}

func renderPromotionPath(tpl *template.Template, libRoot string, data map[string]string) (string, error) {
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, data); err != nil {
		return "", err
	}
	raw := filepath.ToSlash(strings.TrimSpace(buf.String()))
	parts := strings.Split(raw, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." {
			continue
		}
		cleanParts = append(cleanParts, p)
	}
	if len(cleanParts) == 0 {
		return "", errors.New("rendered promotion path is empty")
	}

	rel := strings.Join(cleanParts, "/")
	ext := filepath.Ext(rel)
	base := strings.TrimSuffix(rel, ext)
	candidate := rel
	for i := 2; ; i++ {
		abs, ok := safeJoinInside(libRoot, candidate)
		if !ok {
			return "", errors.New("rendered promotion path escapes target library")
		}
		if _, err := os.Stat(abs); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
}

func safeJoinInside(root, rel string) (string, bool) {
	if root == "" || rel == "" {
		return "", false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	joined := filepath.Join(absRoot, filepath.FromSlash(rel))
	r, err := filepath.Rel(absRoot, joined)
	if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return "", false
	}
	return joined, true
}

func copyFileAtomic(srcPath, dstPath string) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	tmpFile, err := os.CreateTemp(filepath.Dir(dstPath), filepath.Base(dstPath)+".promote-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmpFile, src); err != nil {
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
