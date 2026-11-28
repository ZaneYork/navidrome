package persistence

import (
	"context"
	"time"

	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/pocketbase/dbx"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("VirtualMediaRepository", func() {
	var (
		ctx  context.Context
		repo model.VirtualMediaRepository
		mfR  model.MediaFileRepository
		plR  model.PlaylistRepository
	)

	BeforeEach(func() {
		ctx = request.WithUser(log.NewContext(context.Background()), adminUser)
		conn := GetDBXBuilder()
		repo = NewVirtualMediaRepository(ctx, conn)
		mfR = NewMediaFileRepository(ctx, conn)
		plR = NewPlaylistRepository(ctx, conn)

		m1 := mf(model.MediaFile{ID: "vm-mf-1", Path: "kuwo/101.mp3", Title: "Song A", Artist: "Artist A", Album: "Album A", Suffix: "mp3", BitRate: 320, Duration: 200})
		m2 := mf(model.MediaFile{ID: "vm-mf-2", Path: "kuwo/102.mp3", Title: "Song B", Artist: "Artist B", Album: "Album B", Suffix: "mp3", BitRate: 320, Duration: 210})
		Expect(mfR.Put(&m1)).To(Succeed())
		Expect(mfR.Put(&m2)).To(Succeed())

		Expect(repo.Put(&model.VirtualMedia{
			MediaFileID:     "vm-mf-1",
			Provider:        "kuwo",
			ExternalID:      "101",
			SearchKeyword:   "Song A",
			CoverURL:        "https://example.com/101.jpg",
			PreferredFormat: "mp3",
			BitRate:         320,
		})).To(Succeed())
		Expect(repo.Put(&model.VirtualMedia{
			MediaFileID:     "vm-mf-2",
			Provider:        "kuwo",
			ExternalID:      "102",
			SearchKeyword:   "Song B",
			PreferredFormat: "mp3",
			BitRate:         320,
		})).To(Succeed())

		DeferCleanup(func() {
			_ = repo.Delete("vm-mf-1")
			_ = repo.Delete("vm-mf-2")
			_ = mfR.Delete("vm-mf-1")
			_ = mfR.Delete("vm-mf-2")
		})
	})

	It("retrieves by media_file_id and external key, preserving non-empty fields on conflict", func() {
		Expect(repo.Put(&model.VirtualMedia{
			MediaFileID: "vm-mf-1",
			Provider:    "kuwo",
			ExternalID:  "101",
		})).To(Succeed())

		got, err := repo.Get("vm-mf-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(got.SearchKeyword).To(Equal("Song A"))
		Expect(got.CoverURL).To(Equal("https://example.com/101.jpg"))

		byExt, err := repo.GetByExternal("kuwo", "101")
		Expect(err).ToNot(HaveOccurred())
		Expect(byExt.MediaFileID).To(Equal("vm-mf-1"))
	})

	It("tracks cache state, unreferenced/unused sets, and promotion candidates", func() {
		now := time.Now().Truncate(time.Second)
		Expect(repo.UpdateCacheState("vm-mf-1", 4096, &now)).To(Succeed())
		Expect(repo.UpdateCacheState("vm-mf-2", 2048, &now)).To(Succeed())

		// Add vm-mf-1 to a playlist and increment its play count.
		pl := &model.Playlist{Name: "Virtual Test Playlist", OwnerID: adminUser.ID}
		pl.AddMediaFilesByID([]string{"vm-mf-1"})
		Expect(plR.Put(pl)).To(Succeed())
		DeferCleanup(func() { _ = plR.Delete(pl.ID) })

		Expect(mfR.IncPlayCount("vm-mf-1", now)).To(Succeed())
		Expect(mfR.IncPlayCount("vm-mf-1", now)).To(Succeed())

		unref, err := repo.ListUnreferenced(nil)
		Expect(err).ToNot(HaveOccurred())
		var unrefIDs []string
		for _, item := range unref {
			unrefIDs = append(unrefIDs, item.MediaFileID)
		}
		Expect(unrefIDs).To(ContainElement("vm-mf-2"))
		Expect(unrefIDs).ToNot(ContainElement("vm-mf-1"))

		unused, err := repo.ListUnusedTracks(nil)
		Expect(err).ToNot(HaveOccurred())
		var unusedIDs []string
		for _, item := range unused {
			unusedIDs = append(unusedIDs, item.MediaFileID)
		}
		Expect(unusedIDs).To(ContainElement("vm-mf-2"))
		Expect(unusedIDs).ToNot(ContainElement("vm-mf-1"))

		// When olderThan is specified, only tracks whose effective timestamp <= cutoff are returned.
		futureCutoff := now.Add(time.Hour)
		unusedBeforeFuture, err := repo.ListUnusedTracks(&futureCutoff)
		Expect(err).ToNot(HaveOccurred())
		Expect(unusedBeforeFuture).To(ContainElement(HaveField("MediaFileID", "vm-mf-2")))

		oldTime := now.Add(-10 * 24 * time.Hour)
		_, err = GetDBXBuilder().NewQuery("UPDATE virtual_media SET cached_at = {:ts}, updated_at = {:ts} WHERE media_file_id = {:id}").
			Bind(dbx.Params{"ts": oldTime, "id": "vm-mf-2"}).Execute()
		Expect(err).ToNot(HaveOccurred())
		cutoff7d := now.Add(-7 * 24 * time.Hour)
		expiredUnused, err := repo.ListUnusedTracks(&cutoff7d)
		Expect(err).ToNot(HaveOccurred())
		Expect(expiredUnused).To(ContainElement(HaveField("MediaFileID", "vm-mf-2")))
		Expect(expiredUnused).ToNot(ContainElement(HaveField("MediaFileID", "vm-mf-1")))

		candidates, err := repo.ListPromotionCandidates(1, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(candidates).To(HaveLen(1))
		Expect(candidates[0].MediaFileID).To(Equal("vm-mf-1"))
		Expect(candidates[0].TotalPlayCount).To(Equal(int64(2)))
		Expect(candidates[0].PlaylistCount).To(Equal(int64(1)))

		stats, err := repo.Stats()
		Expect(err).ToNot(HaveOccurred())
		Expect(stats.TotalTracks).To(BeNumerically(">=", 2))
		Expect(stats.UnreferencedBytes).To(BeNumerically(">=", 2048))
		Expect(stats.PromotionCandidates).To(BeNumerically(">=", 1))

		Expect(repo.SetPromotionStatus("vm-mf-1", model.PromotionStatusPromoted, "real-mf-1")).To(Succeed())
		afterPromote, err := repo.ListPromotionCandidates(1, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(afterPromote).To(BeEmpty())
	})
})
