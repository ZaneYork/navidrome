package persistence

import (
	"context"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/conf/configtest"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("expandHanVariants", func() {
	BeforeEach(func() {
		DeferCleanup(configtest.SetupConfig())
	})

	It("returns only the original term when Search.HantWithHans is disabled", func() {
		conf.Server.Search.HantWithHans = false
		Expect(expandHanVariants("周杰伦")).To(Equal([]string{"周杰伦"}))
	})

	It("returns only the original term for non-CJK queries", func() {
		conf.Server.Search.HantWithHans = true
		Expect(expandHanVariants("beatles")).To(Equal([]string{"beatles"}))
	})

	It("expands Simplified Chinese to Traditional variants", func() {
		conf.Server.Search.HantWithHans = true
		Expect(expandHanVariants("周杰伦")).To(ConsistOf("周杰伦", "周杰倫"))
		Expect(expandHanVariants("头发")).To(ConsistOf("头发", "頭髮"))
		Expect(expandHanVariants("台湾")).To(ConsistOf("台湾", "臺灣", "台灣"))
	})

	It("expands Traditional Chinese back to Simplified", func() {
		conf.Server.Search.HantWithHans = true
		Expect(expandHanVariants("周杰倫")).To(ConsistOf("周杰倫", "周杰伦"))
		Expect(expandHanVariants("頭髮")).To(ConsistOf("頭髮", "头发"))
	})

	It("deduplicates words identical in Simplified and Traditional", func() {
		conf.Server.Search.HantWithHans = true
		Expect(expandHanVariants("晴天")).To(Equal([]string{"晴天"}))
	})
})

var _ = Describe("Hant/Hans Search Integration", func() {
	var mr model.MediaFileRepository

	BeforeEach(func() {
		DeferCleanup(configtest.SetupConfig())
		conf.Server.Search.Backend = "fts"
		conf.Server.Search.FullString = false
		conf.Server.Search.HantWithHans = true

		ctx := log.NewContext(context.TODO())
		ctx = request.WithUser(ctx, adminUser)
		conn := GetDBXBuilder()
		mr = NewMediaFileRepository(ctx, conn)

		hantTrack := model.MediaFile{
			ID:        "hant-test-1",
			LibraryID: 1,
			Path:      "P/hant-test-1.mp3",
			Title:     "髮如雪",
			Album:     "十一月的蕭邦",
			Artist:    "周杰倫",
		}
		hansTrack := model.MediaFile{
			ID:        "hans-test-1",
			LibraryID: 1,
			Path:      "P/hans-test-1.mp3",
			Title:     "发如雪(简体版)",
			Album:     "十一月的萧邦",
			Artist:    "周杰伦",
		}
		Expect(mr.Put(&hantTrack)).To(Succeed())
		Expect(mr.Put(&hansTrack)).To(Succeed())
		DeferCleanup(func() {
			_ = mr.Delete("hant-test-1")
			_ = mr.Delete("hans-test-1")
		})
	})

	It("matches both Traditional and Simplified tracks when searching in Simplified", func() {
		results, err := mr.Search("周杰伦", model.QueryOptions{Max: 10})
		Expect(err).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(2))
	})

	It("matches both Simplified and Traditional tracks when searching in Traditional", func() {
		results, err := mr.Search("周杰倫", model.QueryOptions{Max: 10})
		Expect(err).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(2))
	})

	It("matches mixed-script multi-word queries", func() {
		results, err := mr.Search("周杰伦 髮如雪", model.QueryOptions{Max: 10})
		Expect(err).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(2))
	})

	It("only matches exact script when Search.HantWithHans is disabled", func() {
		conf.Server.Search.HantWithHans = false
		results, err := mr.Search("周杰伦", model.QueryOptions{Max: 10})
		Expect(err).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(1))
		Expect(results[0].ID).To(Equal("hans-test-1"))
	})

	It("supports bidirectional Hant/Hans matching in legacy backend", func() {
		conf.Server.Search.Backend = "legacy"
		results, err := mr.Search("周杰伦", model.QueryOptions{Max: 10})
		Expect(err).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(2))
	})
})
