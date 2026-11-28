package virtual

import (
	"context"
	"testing"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/tests"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestVirtual(t *testing.T) {
	tests.Init(t, true)
	conf.Server.DbPath = "file::memory:?cache=shared&_foreign_keys=on"
	defer db.Init(context.Background())()
	log.SetLevel(log.LevelFatal)
	RegisterFailHandler(Fail)
	RunSpecs(t, "Virtual Suite")
}

var _ = Describe("SearchTrigger", func() {
	var (
		now     time.Time
		trigger *SearchTrigger
	)

	BeforeEach(func() {
		now = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		trigger = NewSearchTrigger(
			func() time.Duration { return 1500 * time.Millisecond },
			func() time.Duration { return 30 * time.Second },
		)
		trigger.nowFn = func() time.Time { return now }
	})

	It("activates automatically when local results are empty", func() {
		act, forced := trigger.ShouldActivate("u1", "青花", 0, 0)
		Expect(act).To(BeTrue())
		Expect(forced).To(BeFalse())
	})

	It("suppresses remote search on first query when local results exist", func() {
		act, forced := trigger.ShouldActivate("u1", "周杰伦", 0, 5)
		Expect(act).To(BeFalse())
		Expect(forced).To(BeFalse())
	})

	It("coalesces rapid duplicate requests within minGap", func() {
		act, forced := trigger.ShouldActivate("u1", "周杰伦", 0, 5)
		Expect(act).To(BeFalse())
		Expect(forced).To(BeFalse())

		now = now.Add(500 * time.Millisecond)
		act, forced = trigger.ShouldActivate("u1", "周杰伦", 0, 5)
		Expect(act).To(BeFalse())
		Expect(forced).To(BeFalse())
	})

	It("force-activates on consecutive repeat search within [minGap, maxWindow] and resets window", func() {
		act, forced := trigger.ShouldActivate("u1", "周杰伦", 0, 5)
		Expect(act).To(BeFalse())
		Expect(forced).To(BeFalse())

		now = now.Add(2 * time.Second)
		act, forced = trigger.ShouldActivate("u1", "周杰伦", 0, 5)
		Expect(act).To(BeTrue())
		Expect(forced).To(BeTrue())

		// Window resets after force activation; an immediate next search does not force again.
		now = now.Add(2 * time.Second)
		act, forced = trigger.ShouldActivate("u1", "周杰伦", 0, 5)
		Expect(act).To(BeFalse())
		Expect(forced).To(BeFalse())
	})

	It("does not force-activate after maxWindow expires or on offset > 0", func() {
		trigger.ShouldActivate("u1", "周杰伦", 0, 5)
		now = now.Add(35 * time.Second)
		act, forced := trigger.ShouldActivate("u1", "周杰伦", 0, 5)
		Expect(act).To(BeFalse())
		Expect(forced).To(BeFalse())

		now = now.Add(2 * time.Second)
		act, forced = trigger.ShouldActivate("u1", "周杰伦", 20, 5)
		Expect(act).To(BeFalse())
		Expect(forced).To(BeFalse())
	})

	It("caches empty remote responses within negativeTTL unless explicitly repeated", func() {
		act, _ := trigger.ShouldActivate("u1", "冷门曲", 0, 0)
		Expect(act).To(BeTrue())
		trigger.RecordEmptyResult("u1", "冷门曲")

		now = now.Add(500 * time.Millisecond)
		act, _ = trigger.ShouldActivate("u1", "冷门曲", 0, 0)
		Expect(act).To(BeFalse())

		// Explicit repeat search overrides negative cache.
		now = now.Add(2 * time.Second)
		act, forced := trigger.ShouldActivate("u1", "冷门曲", 0, 0)
		Expect(act).To(BeTrue())
		Expect(forced).To(BeTrue())
	})
})

var _ = Describe("ParseSearchQuery", func() {
	It("parses explicit triggers, soft trailing bang, and symbol-only inputs safely", func() {
		Expect(ParseSearchQuery("")).To(Equal(ParsedSearchQuery{}))
		Expect(ParseSearchQuery(`""`)).To(Equal(ParsedSearchQuery{}))
		Expect(ParseSearchQuery("   ")).To(Equal(ParsedSearchQuery{}))
		Expect(ParseSearchQuery("*")).To(Equal(ParsedSearchQuery{}))

		Expect(ParseSearchQuery("晴天")).To(Equal(ParsedSearchQuery{
			Raw:   "晴天",
			Query: "晴天",
		}))

		Expect(ParseSearchQuery("晴天！")).To(Equal(ParsedSearchQuery{
			Raw:           "晴天！",
			Query:         "晴天",
			ExplicitForce: true,
		}))

		Expect(ParseSearchQuery("晴天！*")).To(Equal(ParsedSearchQuery{
			Raw:           "晴天！",
			Query:         "晴天",
			ExplicitForce: true,
		}))

		Expect(ParseSearchQuery("晴天!!")).To(Equal(ParsedSearchQuery{
			Raw:           "晴天!!",
			Query:         "晴天",
			ExplicitForce: true,
		}))

		Expect(ParseSearchQuery("@晴天")).To(Equal(ParsedSearchQuery{
			Raw:           "@晴天",
			Query:         "晴天",
			ExplicitForce: true,
		}))

		Expect(ParseSearchQuery("＠晴天")).To(Equal(ParsedSearchQuery{
			Raw:           "＠晴天",
			Query:         "晴天",
			ExplicitForce: true,
		}))

		Expect(ParseSearchQuery("@晴天！")).To(Equal(ParsedSearchQuery{
			Raw:           "@晴天！",
			Query:         "晴天",
			ExplicitForce: true,
		}))

		Expect(ParseSearchQuery("Yeah!")).To(Equal(ParsedSearchQuery{
			Raw:              "Yeah!",
			Query:            "Yeah",
			SoftTrailingBang: true,
		}))

		Expect(ParseSearchQuery("晴天 ")).To(Equal(ParsedSearchQuery{
			Raw:           "晴天 ",
			Query:         "晴天",
			ExplicitForce: true,
			TrailingSpace: true,
		}))

		Expect(ParseSearchQuery("晴天 *")).To(Equal(ParsedSearchQuery{
			Raw:           "晴天 ",
			Query:         "晴天",
			ExplicitForce: true,
			TrailingSpace: true,
		}))

		Expect(ParseSearchQuery("晴天\u3000")).To(Equal(ParsedSearchQuery{
			Raw:           "晴天\u3000",
			Query:         "晴天",
			ExplicitForce: true,
			TrailingSpace: true,
		}))

		for _, symOnly := range []string{"@", "＠", "！", "!!", "!"} {
			Expect(ParseSearchQuery(symOnly)).To(Equal(ParsedSearchQuery{
				Raw: symOnly,
			}), symOnly)
		}
	})
})

var _ = Describe("ClientFilterAdaptation", func() {
	It("adapts trailing-space, symbol-trigger, auto-virtual, and HantWithHans matches without mutating inputs", func() {
		// Trailing space splices space into matching title and annotates non-title virtual tracks.
		inSpace := model.MediaFiles{
			{ID: "v1", Title: "晴天", LibraryID: 2},
			{ID: "v2", Title: "像晴天像雨天", LibraryID: 2},
			{ID: "v3", Title: "稻香", Artist: "周杰伦", LibraryID: 2},
		}
		outSpace := AdaptForClientFilter(inSpace, ParseSearchQuery("晴天 "), 2, true, false)
		Expect(inSpace[0].Title).To(Equal("晴天")) // original slice untouched
		Expect(outSpace[0].Title).To(Equal("晴天 "))
		Expect(outSpace[1].Title).To(Equal("像晴天 像雨天"))
		Expect(outSpace[2].Title).To(Equal("稻香 [在线 晴天 ]"))

		// Trailing-space artist query when title does not include artist.
		artistSpace := AdaptForClientFilter(
			model.MediaFiles{{ID: "v4", Title: "像晴天像雨天", Artist: "汪苏泷", LibraryID: 2}},
			ParseSearchQuery("汪苏泷 "), 2, true, false,
		)
		Expect(artistSpace[0].Title).To(Equal("像晴天像雨天 [在线 汪苏泷 ]"))

		// Symbol trigger marks virtual and local tracks so client filters keep both.
		symOut := AdaptForClientFilter(
			model.MediaFiles{
				{ID: "v1", Title: "晴天", LibraryID: 2},
				{ID: "l1", Title: "晴天", LibraryID: 1},
			},
			ParseSearchQuery("晴天！"), 2, true, false,
		)
		Expect(symOut[0].Title).To(Equal("晴天 [在线·晴天！]"))
		Expect(symOut[1].Title).To(Equal("晴天 [晴天！]"))

		// Auto-activated virtual search annotates non-matching virtual title only.
		autoOut := AdaptForClientFilter(
			model.MediaFiles{
				{ID: "v5", Title: "蓝多多来了", LibraryID: 2},
				{ID: "v6", Title: "哈哈哈哈", LibraryID: 2},
			},
			ParseSearchQuery("哈哈哈哈"), 2, true, false,
		)
		Expect(autoOut[0].Title).To(Equal("蓝多多来了 [在线·哈哈哈哈]"))
		Expect(autoOut[1].Title).To(Equal("哈哈哈哈"))

		// HantWithHans cross-script match is adapted while same-script artist match is untouched.
		hantOut := AdaptForClientFilter(
			model.MediaFiles{
				{ID: "h1", Title: "愛情轉移", Artist: "陳奕迅", Album: "認了吧", LibraryID: 1},
				{ID: "l2", Title: "稻香", Artist: "周杰伦", Album: "魔杰座", LibraryID: 1},
			},
			ParseSearchQuery("爱情转移"), 2, false, true,
		)
		Expect(hantOut[0].Title).To(Equal("愛情轉移 [爱情转移]"))

		sameScriptArtist := AdaptForClientFilter(
			model.MediaFiles{{ID: "l2", Title: "稻香", Artist: "周杰伦", Album: "魔杰座", LibraryID: 1}},
			ParseSearchQuery("周杰伦"), 2, false, true,
		)
		Expect(sameScriptArtist[0].Title).To(Equal("稻香"))

		// Normal non-activated search with HantWithHans=false leaves titles untouched.
		plainOut := AdaptForClientFilter(inSpace, ParseSearchQuery("晴天"), 2, false, false)
		Expect(plainOut[0].Title).To(Equal("晴天"))
		Expect(plainOut[2].Title).To(Equal("稻香"))

		// Albums & Artists HantWithHans adaptation.
		albumsOut := AdaptAlbumsForClientFilter(
			model.Albums{
				{ID: "al1", Name: "認了吧", AlbumArtist: "陳奕迅"},
				{ID: "al2", Name: "陈奕迅精选", AlbumArtist: "陈奕迅"},
			},
			"陈奕迅*", true,
		)
		Expect(albumsOut[0].Name).To(Equal("認了吧 [陈奕迅]"))
		Expect(albumsOut[1].Name).To(Equal("陈奕迅精选"))

		artistsOut := AdaptArtistsForClientFilter(
			model.Artists{
				{ID: "ar1", Name: "陳奕迅"},
				{ID: "ar2", Name: "陈奕迅"},
			},
			"陈奕迅*", true,
		)
		Expect(artistsOut[0].Name).To(Equal("陳奕迅 [陈奕迅]"))
		Expect(artistsOut[1].Name).To(Equal("陈奕迅"))
	})
})
