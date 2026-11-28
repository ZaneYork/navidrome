package virtual

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/conf/configtest"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/tests"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fakeProviderClient struct {
	tracks         []ProviderTrack
	searchCalls    atomic.Int32
	lastSearchSize atomic.Int32
	streamCalls    atomic.Int32
	streamFormat   atomic.Value
	streamBytes    []byte
	coverBytes     []byte
	searchErr      error
	streamErr      error
}

func (f *fakeProviderClient) Search(_ context.Context, _ string, _ string, _, size int) ([]ProviderTrack, error) {
	f.searchCalls.Add(1)
	f.lastSearchSize.Store(int32(size))
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	return f.tracks, nil
}

func (f *fakeProviderClient) DownloadStream(_ context.Context, _, _, _, preferredFormat, dstPath string) (*DownloadedStream, error) {
	f.streamCalls.Add(1)
	f.streamFormat.Store(preferredFormat)
	if f.streamErr != nil {
		return nil, f.streamErr
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return nil, err
	}
	data := f.streamBytes
	if len(data) == 0 {
		data = []byte("ID3-virtual-mp3-data")
	}
	if err := os.WriteFile(dstPath, data, 0o644); err != nil {
		return nil, err
	}
	fmtOut := preferredFormat
	if fmtOut == "" || fmtOut == "best" {
		fmtOut = "mp3"
	}
	return &DownloadedStream{
		Format:   fmtOut,
		BitRate:  320,
		Duration: 245,
		Size:     int64(len(data)),
	}, nil
}

func (f *fakeProviderClient) FetchCover(_ context.Context, _, _, _ string) (io.ReadCloser, error) {
	data := f.coverBytes
	if len(data) == 0 {
		data = []byte("fake-cover-bytes")
	}
	return io.NopCloser(strings.NewReader(string(data))), nil
}

func setupVirtualTestEnv() (context.Context, model.DataStore, string) {
	DeferCleanup(configtest.SetupConfig())
	tmpDir := GinkgoT().TempDir()
	resolvedTmp, err := filepath.EvalSymlinks(tmpDir)
	if err == nil {
		tmpDir = resolvedTmp
	}
	conf.Server.DataFolder = conf.NewDir(tmpDir)
	conf.Server.MusicFolder = filepath.Join(tmpDir, "music")
	_ = os.MkdirAll(conf.Server.MusicFolder, 0o755)
	conf.Server.Virtual.Enabled = true
	conf.Server.Virtual.ProviderURL = "http://127.0.0.1:8765"
	conf.Server.Virtual.CacheDir = filepath.Join(tmpDir, "virtual-cache")
	conf.Server.Virtual.RepeatSearchMinGap = 10 * time.Millisecond
	conf.Server.Virtual.RepeatSearchMaxWindow = 5 * time.Second

	sqlDB := db.Db()
	for _, stmt := range []string{
		"DELETE FROM virtual_media",
		"DELETE FROM playlist_tracks",
		"DELETE FROM playlist",
		"DELETE FROM annotation",
		"DELETE FROM bookmark",
		"DELETE FROM media_file",
		"DELETE FROM album",
		"DELETE FROM library_artist",
		"DELETE FROM artist",
		"DELETE FROM library WHERE id != 1",
		"DELETE FROM user",
	} {
		_, err := sqlDB.Exec(stmt)
		Expect(err).ToNot(HaveOccurred(), stmt)
	}

	ds := persistence.New(sqlDB)
	ctx := log.NewContext(context.Background())
	admin := model.User{ID: "admin-1", UserName: "admin", Name: "Admin", IsAdmin: true}
	Expect(ds.User(ctx).Put(&admin)).To(Succeed())
	ctx = request.WithUser(ctx, admin)
	return ctx, ds, tmpDir
}

var _ = Describe("Service", func() {
	It("activates on empty local results, force-activates on repeat search, caches audio, and stays playlist-compatible", func() {
		ctx, ds, _ := setupVirtualTestEnv()
		DeferCleanup(configtest.SetupConfig())

		fake := &fakeProviderClient{
			tracks: []ProviderTrack{
				{
					Provider:      "kuwo",
					ExternalID:    "9001",
					Title:         "青花",
					Artist:        "周传雄",
					Album:         "蓝色土耳其",
					Duration:      295,
					Format:        "mp3",
					BitRate:       320,
					CoverURL:      "https://img.example/9001.jpg",
					SearchKeyword: "青花",
				},
			},
		}

		svc := NewWithClient(ds, tests.NewMockScanner(), nil, fake).(*service)
		now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		svc.trigger.nowFn = func() time.Time { return now }

		// 1. Local has results -> first search should NOT hit virtual provider.
		localSongs := model.MediaFiles{{ID: "local-1", Title: "本地曲"}}
		res, activated, err := svc.SearchIfNeeded(ctx, "周传雄", 0, localSongs, 20, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(activated).To(BeFalse())
		Expect(res).To(HaveLen(1))
		Expect(fake.searchCalls.Load()).To(Equal(int32(0)))

		// 2. Explicit force bypasses local results > 0 and puts virtual tracks first.
		res, activated, err = svc.SearchIfNeeded(ctx, "周传雄", 0, localSongs, 20, true)
		Expect(err).ToNot(HaveOccurred())
		Expect(activated).To(BeTrue())
		Expect(res).To(HaveLen(2))
		Expect(res[0].Title).To(Equal("青花"))
		Expect(res[1].ID).To(Equal("local-1"))
		Expect(fake.searchCalls.Load()).To(Equal(int32(1)))

		// 2b. Pagination (offset > 0) never triggers remote even when force=true.
		res, activated, err = svc.SearchIfNeeded(ctx, "周传雄", 20, localSongs, 20, true)
		Expect(err).ToNot(HaveOccurred())
		Expect(activated).To(BeFalse())
		Expect(res).To(HaveLen(1))
		Expect(fake.searchCalls.Load()).To(Equal(int32(1)))

		// 3. Consecutive repeat search with same keyword -> force-activates and puts virtual tracks first.
		Expect(svc.SearchIfNeeded(ctx, "陈奕迅", 0, localSongs, 20, false)).Error().ToNot(HaveOccurred())
		now = now.Add(2 * time.Second)
		res, activated, err = svc.SearchIfNeeded(ctx, "陈奕迅", 0, localSongs, 20, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(activated).To(BeTrue())
		Expect(res).To(HaveLen(2))
		Expect(fake.searchCalls.Load()).To(Equal(int32(2)))

		// 4. Empty local results -> auto-activates without waiting for repeat search.
		res, activated, err = svc.SearchIfNeeded(ctx, "青花", 0, nil, 20, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(activated).To(BeTrue())
		Expect(res).To(HaveLen(1))
		Expect(fake.searchCalls.Load()).To(Equal(int32(3)))

		// 4. Virtual track can be added to a native playlist cleanly.
		vmTrack := res[0]
		pl := &model.Playlist{Name: "Online Favs", OwnerID: "admin-1"}
		pl.AddMediaFilesByID([]string{vmTrack.ID})
		Expect(ds.Playlist(ctx).Put(pl)).To(Succeed())
		loadedPl, err := ds.Playlist(ctx).GetWithTracks(pl.ID, false, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(loadedPl.Tracks).To(HaveLen(1))
		Expect(loadedPl.Tracks[0].MediaFileID).To(Equal(vmTrack.ID))

		// 5. EnsureCached downloads on first play and serves cached file on second play.
		Expect(svc.EnsureCached(ctx, &vmTrack)).To(Succeed())
		Expect(fake.streamCalls.Load()).To(Equal(int32(1)))
		Expect(vmTrack.AbsolutePath()).To(BeAnExistingFile())

		Expect(svc.EnsureCached(ctx, &vmTrack)).To(Succeed())
		Expect(fake.streamCalls.Load()).To(Equal(int32(1)))
	})

	It("requests SearchResultLimit from provider regardless of caller limit and slices returned tracks", func() {
		ctx, ds, _ := setupVirtualTestEnv()
		DeferCleanup(configtest.SetupConfig())
		conf.Server.Virtual.SearchResultLimit = 20

		tracks := make([]ProviderTrack, 0, 20)
		for i := 1; i <= 20; i++ {
			tracks = append(tracks, ProviderTrack{
				Provider:   "kuwo",
				ExternalID: string(rune('a' + i - 1)),
				Title:      "Track",
				Artist:     "Artist",
				Album:      "Album",
				Format:     "mp3",
			})
		}
		fake := &fakeProviderClient{tracks: tracks}
		svc := NewWithClient(ds, tests.NewMockScanner(), nil, fake).(*service)

		res, activated, err := svc.SearchIfNeeded(ctx, "test", 0, nil, 15, false)
		Expect(err).ToNot(HaveOccurred())
		Expect(activated).To(BeTrue())
		Expect(fake.lastSearchSize.Load()).To(Equal(int32(20)))
		Expect(res).To(HaveLen(15))
	})
})
