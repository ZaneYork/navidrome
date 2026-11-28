package virtual

import (
	"context"
	"os"
	"path/filepath"
	"time"

	_ "github.com/navidrome/navidrome/adapters/gotaglib"
	"github.com/navidrome/navidrome/conf/configtest"
	_ "github.com/navidrome/navidrome/core/storage/local"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/tests"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type stubPromotionScanner struct {
	ds      model.DataStore
	fixture []byte
}

func (s *stubPromotionScanner) ScanAll(context.Context, bool) ([]string, error) { return nil, nil }
func (s *stubPromotionScanner) Status(context.Context) (*model.ScannerStatus, error) {
	return &model.ScannerStatus{}, nil
}
func (s *stubPromotionScanner) ScanFolders(ctx context.Context, _ bool, targets []model.ScanTarget) ([]string, error) {
	for _, t := range targets {
		lib, err := s.ds.Library(ctx).Get(t.LibraryID)
		if err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(filepath.Join(lib.Path, filepath.FromSlash(t.FolderPath)))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			relPath := filepath.ToSlash(filepath.Join(t.FolderPath, e.Name()))
			info, _ := e.Info()
			var sz int64
			if info != nil {
				sz = info.Size()
			}
			realMF := model.MediaFile{
				ID:          "real-promoted-001",
				PID:         "real-promoted-001",
				LibraryID:   lib.ID,
				LibraryPath: lib.Path,
				Path:        relPath,
				Title:       "青花",
				Album:       "蓝色土耳其",
				Artist:      "周传雄",
				AlbumArtist: "周传雄",
				Suffix:      "flac",
				Size:        sz,
				Duration:    295,
				BitRate:     950,
				Lyrics:      "[]",
			}
			if err := s.ds.MediaFile(ctx).Put(&realMF); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}

var _ = Describe("Maintenance and Promotion", func() {
	It("cleans unreferenced cache and unused tracks safely without touching playlist tracks", func() {
		ctx, ds, _ := setupVirtualTestEnv()
		DeferCleanup(configtest.SetupConfig())

		fake := &fakeProviderClient{
			tracks: []ProviderTrack{
				{Provider: "kuwo", ExternalID: "1", Title: "InPlaylist", Artist: "A", Album: "B", Format: "mp3"},
				{Provider: "kuwo", ExternalID: "2", Title: "Unused", Artist: "A", Album: "B", Format: "mp3"},
			},
		}
		svc := NewWithClient(ds, tests.NewMockScanner(), nil, fake).(*service)

		songs, _, err := svc.SearchIfNeeded(ctx, "test", 0, nil, 20, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(songs).To(HaveLen(2))

		Expect(svc.EnsureCached(ctx, &songs[0])).To(Succeed())
		Expect(svc.EnsureCached(ctx, &songs[1])).To(Succeed())

		// Add songs[0] to a playlist so it is referenced.
		pl := &model.Playlist{Name: "Keep Me", OwnerID: "admin-1"}
		pl.AddMediaFilesByID([]string{songs[0].ID})
		Expect(ds.Playlist(ctx).Put(pl)).To(Succeed())

		stats, err := svc.Stats(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(stats.TotalTracks).To(Equal(int64(2)))
		Expect(stats.ReferencedTracks).To(Equal(int64(1)))
		Expect(stats.UnreferencedCached).To(Equal(int64(1)))

		// Clean unreferenced cache -> only songs[1] audio file removed; songs[0] stays.
		res, err := svc.CleanCache(ctx, "unreferenced", 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(res.RemovedFiles).To(Equal(1))
		Expect(songs[0].AbsolutePath()).To(BeAnExistingFile())
		Expect(songs[1].AbsolutePath()).ToNot(BeAnExistingFile())

		// Clean unused tracks -> songs[1] DB row removed; songs[0] stays.
		unusedRes, err := svc.CleanUnusedTracks(ctx, 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(unusedRes.RemovedRows).To(Equal(1))
		_, err = ds.MediaFile(ctx).Get(songs[0].ID)
		Expect(err).ToNot(HaveOccurred())
		_, err = ds.MediaFile(ctx).Get(songs[1].ID)
		Expect(err).To(Equal(model.ErrNotFound))
	})

	It("cleans only unplayed unreferenced virtual tracks older than retention days and prunes empty albums", func() {
		ctx, ds, _ := setupVirtualTestEnv()
		DeferCleanup(configtest.SetupConfig())

		fake := &fakeProviderClient{
			tracks: []ProviderTrack{
				{Provider: "kuwo", ExternalID: "10", Title: "OldUnused", Artist: "ArtistOld", Album: "AlbumOld", Format: "mp3"},
				{Provider: "kuwo", ExternalID: "11", Title: "RecentUnused", Artist: "ArtistRecent", Album: "AlbumRecent", Format: "mp3"},
				{Provider: "kuwo", ExternalID: "12", Title: "OldStarred", Artist: "ArtistStar", Album: "AlbumStar", Format: "mp3"},
				{Provider: "kuwo", ExternalID: "13", Title: "OldPlayed", Artist: "ArtistPlay", Album: "AlbumPlay", Format: "mp3"},
				{Provider: "kuwo", ExternalID: "14", Title: "OldPlaylist", Artist: "ArtistPl", Album: "AlbumPl", Format: "mp3"},
			},
		}
		svc := NewWithClient(ds, tests.NewMockScanner(), nil, fake).(*service)

		songs, _, err := svc.SearchIfNeeded(ctx, "retention", 0, nil, 20, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(songs).To(HaveLen(5))

		// Star songs[2], mark play_count on songs[3], add songs[4] to playlist.
		Expect(ds.MediaFile(ctx).SetStar(true, songs[2].ID)).To(Succeed())
		Expect(ds.MediaFile(ctx).IncPlayCount(songs[3].ID, time.Now().Add(-8*24*time.Hour))).To(Succeed())
		pl := &model.Playlist{Name: "Retention Playlist", OwnerID: "admin-1"}
		pl.AddMediaFilesByID([]string{songs[4].ID})
		Expect(ds.Playlist(ctx).Put(pl)).To(Succeed())

		oldTime := time.Now().Add(-8 * 24 * time.Hour)
		recentTime := time.Now().Add(-3 * 24 * time.Hour)
		for _, id := range []string{songs[0].ID, songs[2].ID, songs[3].ID, songs[4].ID} {
			_, err = db.Db().Exec("UPDATE virtual_media SET updated_at = ? WHERE media_file_id = ?", oldTime, id)
			Expect(err).ToNot(HaveOccurred())
		}
		_, err = db.Db().Exec("UPDATE virtual_media SET updated_at = ? WHERE media_file_id = ?", recentTime, songs[1].ID)
		Expect(err).ToNot(HaveOccurred())

		res, err := svc.CleanUnusedTracks(ctx, 7)
		Expect(err).ToNot(HaveOccurred())
		Expect(res.RemovedRows).To(Equal(1))

		// Old unused deleted + its empty album purged; others preserved.
		_, err = ds.MediaFile(ctx).Get(songs[0].ID)
		Expect(err).To(Equal(model.ErrNotFound))
		_, err = ds.Album(ctx).Get(songs[0].AlbumID)
		Expect(err).To(Equal(model.ErrNotFound))

		for _, kept := range songs[1:] {
			_, err = ds.MediaFile(ctx).Get(kept.ID)
			Expect(err).ToNot(HaveOccurred())
		}
	})

	It("promotes hot virtual track into target library, migrates playlists & play counts, and deletes old virtual cache", func() {
		ctx, ds, tmpDir := setupVirtualTestEnv()
		DeferCleanup(configtest.SetupConfig())

		fake := &fakeProviderClient{
			tracks: []ProviderTrack{
				{Provider: "kuwo", ExternalID: "888", Title: "青花", Artist: "周传雄", Album: "蓝色土耳其", Format: "mp3", CoverURL: "https://img.example/888.jpg"},
			},
			streamBytes: []byte("fLaC-upgraded-lossless-payload"),
		}
		scanner := &stubPromotionScanner{ds: ds}
		svc := NewWithClient(ds, scanner, nil, fake).(*service)

		songs, _, err := svc.SearchIfNeeded(ctx, "青花", 0, nil, 20, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(songs).To(HaveLen(1))
		oldMF := songs[0]
		Expect(svc.EnsureCached(ctx, &oldMF)).To(Succeed())
		oldCachePath := oldMF.AbsolutePath()
		Expect(oldCachePath).To(BeAnExistingFile())

		// Record play counts and playlist membership on the virtual track.
		now := time.Now()
		Expect(ds.MediaFile(ctx).IncPlayCount(oldMF.ID, now)).To(Succeed())
		Expect(ds.MediaFile(ctx).IncPlayCount(oldMF.ID, now)).To(Succeed())
		Expect(ds.MediaFile(ctx).SetStar(true, oldMF.ID)).To(Succeed())

		pl := &model.Playlist{Name: "Favorites", OwnerID: "admin-1"}
		pl.AddMediaFilesByID([]string{oldMF.ID})
		Expect(ds.Playlist(ctx).Put(pl)).To(Succeed())

		candidates, err := svc.ListPromotionCandidates(ctx, 2, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(candidates).To(HaveLen(1))
		Expect(candidates[0].MediaFileID).To(Equal(oldMF.ID))
		Expect(candidates[0].TotalPlayCount).To(Equal(int64(2)))

		targetLib := &model.Library{Name: "Target Library", Path: filepath.Join(tmpDir, "target-music")}
		Expect(ds.Library(ctx).Put(targetLib)).To(Succeed())

		results, err := svc.ApprovePromotions(ctx, PromoteRequest{
			MediaFileIDs:    []string{oldMF.ID},
			TargetLibraryID: targetLib.ID,
			Quality:         "upgrade_flac",
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(1))
		Expect(results[0].Status).To(Equal("promoted"))
		Expect(results[0].NewMediaFileID).To(Equal("real-promoted-001"))
		Expect(results[0].Format).To(Equal("flac"))
		Expect(fake.streamFormat.Load()).To(Equal("flac"))

		// Target file exists in normal library; old virtual cache file and media_file row are removed.
		expectedDst := filepath.Join(targetLib.Path, "周传雄", "蓝色土耳其", "青花.flac")
		Expect(expectedDst).To(BeAnExistingFile())
		Expect(oldCachePath).ToNot(BeAnExistingFile())

		_, err = ds.MediaFile(ctx).Get(oldMF.ID)
		Expect(err).To(Equal(model.ErrNotFound))

		// Playlist and annotations are preserved on the promoted real track.
		updatedPl, err := ds.Playlist(ctx).GetWithTracks(pl.ID, false, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(updatedPl.Tracks).To(HaveLen(1))
		Expect(updatedPl.Tracks[0].MediaFileID).To(Equal("real-promoted-001"))

		promotedMF, err := ds.MediaFile(ctx).Get("real-promoted-001")
		Expect(err).ToNot(HaveOccurred())
		Expect(promotedMF.PlayCount).To(Equal(int64(2)))
		Expect(promotedMF.Starred).To(BeTrue())
	})
})
