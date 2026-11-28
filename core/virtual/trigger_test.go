package virtual

import (
	"context"
	"testing"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/log"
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

		for _, symOnly := range []string{"@", "＠", "！", "!!", "!"} {
			Expect(ParseSearchQuery(symOnly)).To(Equal(ParsedSearchQuery{
				Raw: symOnly,
			}), symOnly)
		}
	})
})
