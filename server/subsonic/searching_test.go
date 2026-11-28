package subsonic

import (
	"context"
	"io"
	"net/http"

	"github.com/Masterminds/squirrel"
	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/conf/configtest"
	"github.com/navidrome/navidrome/core/auth"
	virtualsvc "github.com/navidrome/navidrome/core/virtual"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/tests"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Search", func() {
	var router *Router
	var ds model.DataStore
	var mockAlbumRepo *tests.MockAlbumRepo
	var mockArtistRepo *tests.MockArtistRepo
	var mockMediaFileRepo *tests.MockMediaFileRepo

	BeforeEach(func() {
		ds = &tests.MockDataStore{}
		auth.Init(ds)

		router = New(ds, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		// Get references to the mock repositories so we can inspect their Options
		mockAlbumRepo = ds.Album(nil).(*tests.MockAlbumRepo)
		mockArtistRepo = ds.Artist(nil).(*tests.MockArtistRepo)
		mockMediaFileRepo = ds.MediaFile(nil).(*tests.MockMediaFileRepo)
	})

	Context("musicFolderId parameter", func() {
		assertQueryOptions := func(filter squirrel.Sqlizer, expectedQuery string, expectedArgs ...any) {
			GinkgoHelper()
			query, args, err := filter.ToSql()
			Expect(err).ToNot(HaveOccurred())
			Expect(query).To(ContainSubstring(expectedQuery))
			Expect(args).To(ContainElements(expectedArgs...))
		}

		Describe("Search2", func() {
			It("scopes all entity types to the requested libraries", func() {
				// The subsonic layer passes the same library_id filter to all three repos; the
				// artist repository translates it to the join-free library_artist predicate itself.
				r := newGetRequest("query=test", "musicFolderId=1")
				ctx := request.WithUser(r.Context(), model.User{
					ID:       "user1",
					UserName: "testuser",
					Libraries: []model.Library{
						{ID: 1, Name: "Library 1"},
						{ID: 2, Name: "Library 2"},
					},
				})
				r = r.WithContext(ctx)

				resp, err := router.Search2(r)

				Expect(err).ToNot(HaveOccurred())
				Expect(resp).ToNot(BeNil())
				Expect(resp.SearchResult2).ToNot(BeNil())

				assertQueryOptions(mockAlbumRepo.Options.Filters, "library_id IN (?)", 1)
				assertQueryOptions(mockMediaFileRepo.Options.Filters, "library_id IN (?)", 1)
				assertQueryOptions(mockArtistRepo.Options.Filters, "library_id IN (?)", 1)
			})

			It("applies no library filter when musicFolderId is not provided", func() {
				r := newGetRequest("query=test") // no musicFolderId → all accessible libraries
				ctx := request.WithUser(r.Context(), model.User{
					ID:       "user1",
					UserName: "testuser",
					Libraries: []model.Library{
						{ID: 1, Name: "Library 1"},
						{ID: 2, Name: "Library 2"},
						{ID: 3, Name: "Library 3"},
					},
				})
				r = r.WithContext(ctx)

				resp, err := router.Search2(r)

				Expect(err).ToNot(HaveOccurred())
				Expect(resp).ToNot(BeNil())
				Expect(resp.SearchResult2).ToNot(BeNil())

				assertQueryOptions(mockAlbumRepo.Options.Filters, "library_id IN (?,?,?)", 1, 2, 3)
				assertQueryOptions(mockMediaFileRepo.Options.Filters, "library_id IN (?,?,?)", 1, 2, 3)
				assertQueryOptions(mockArtistRepo.Options.Filters, "library_id IN (?,?,?)", 1, 2, 3)
			})

			It("should return empty results when user has no accessible libraries", func() {
				r := newGetRequest("query=test")
				ctx := request.WithUser(r.Context(), model.User{
					ID:        "user1",
					UserName:  "testuser",
					Libraries: []model.Library{}, // No libraries
				})
				r = r.WithContext(ctx)

				resp, err := router.Search2(r)

				Expect(err).ToNot(HaveOccurred())
				Expect(resp).ToNot(BeNil())
				Expect(resp.SearchResult2).ToNot(BeNil())
				Expect(mockAlbumRepo.Options.Filters).To(BeNil())
				Expect(mockArtistRepo.Options.Filters).To(BeNil())
				Expect(mockMediaFileRepo.Options.Filters).To(BeNil())
			})

			It("should return error for inaccessible musicFolderId", func() {
				r := newGetRequest("query=test", "musicFolderId=999")
				ctx := request.WithUser(r.Context(), model.User{
					ID:        "user1",
					UserName:  "testuser",
					Libraries: []model.Library{{ID: 1, Name: "Library 1"}},
				})
				r = r.WithContext(ctx)

				resp, err := router.Search2(r)

				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("Library 999 not found or not accessible"))
				Expect(resp).To(BeNil())
			})
		})

		Describe("Search3", func() {
			It("scopes all entity types to the requested libraries", func() {
				r := newGetRequest("query=test", "musicFolderId=1")
				ctx := request.WithUser(r.Context(), model.User{
					ID:       "user1",
					UserName: "testuser",
					Libraries: []model.Library{
						{ID: 1, Name: "Library 1"},
						{ID: 2, Name: "Library 2"},
					},
				})
				r = r.WithContext(ctx)

				resp, err := router.Search3(r)

				Expect(err).ToNot(HaveOccurred())
				Expect(resp).ToNot(BeNil())
				Expect(resp.SearchResult3).ToNot(BeNil())

				assertQueryOptions(mockAlbumRepo.Options.Filters, "library_id IN (?)", 1)
				assertQueryOptions(mockMediaFileRepo.Options.Filters, "library_id IN (?)", 1)
				assertQueryOptions(mockArtistRepo.Options.Filters, "library_id IN (?)", 1)
			})

			It("applies no library filter when musicFolderId is not provided", func() {
				r := newGetRequest("query=test") // no musicFolderId → all accessible libraries
				ctx := request.WithUser(r.Context(), model.User{
					ID:       "user1",
					UserName: "testuser",
					Libraries: []model.Library{
						{ID: 1, Name: "Library 1"},
						{ID: 2, Name: "Library 2"},
						{ID: 3, Name: "Library 3"},
					},
				})
				r = r.WithContext(ctx)

				resp, err := router.Search3(r)

				Expect(err).ToNot(HaveOccurred())
				Expect(resp).ToNot(BeNil())
				Expect(resp.SearchResult3).ToNot(BeNil())

				assertQueryOptions(mockAlbumRepo.Options.Filters, "library_id IN (?,?,?)", 1, 2, 3)
				assertQueryOptions(mockMediaFileRepo.Options.Filters, "library_id IN (?,?,?)", 1, 2, 3)
				assertQueryOptions(mockArtistRepo.Options.Filters, "library_id IN (?,?,?)", 1, 2, 3)
			})

			It("should return empty results when user has no accessible libraries", func() {
				r := newGetRequest("query=test")
				ctx := request.WithUser(r.Context(), model.User{
					ID:        "user1",
					UserName:  "testuser",
					Libraries: []model.Library{}, // No libraries
				})
				r = r.WithContext(ctx)

				resp, err := router.Search3(r)

				Expect(err).ToNot(HaveOccurred())
				Expect(resp).ToNot(BeNil())
				Expect(resp.SearchResult3).ToNot(BeNil())
				Expect(mockAlbumRepo.Options.Filters).To(BeNil())
				Expect(mockArtistRepo.Options.Filters).To(BeNil())
				Expect(mockMediaFileRepo.Options.Filters).To(BeNil())
			})

			It("should return error for inaccessible musicFolderId", func() {
				// Test that the endpoint returns an error when user tries to access a library they don't have access to
				r := newGetRequest("query=test", "musicFolderId=999")
				ctx := request.WithUser(r.Context(), model.User{
					ID:        "user1",
					UserName:  "testuser",
					Libraries: []model.Library{{ID: 1, Name: "Library 1"}},
				})
				r = r.WithContext(ctx)

				resp, err := router.Search3(r)

				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("Library 999 not found or not accessible"))
				Expect(resp).To(BeNil())
			})
		})
	})

	Describe("artwork emission", func() {
		newSearchRequest := func() *http.Request {
			r := newGetRequest("query=test")
			ctx := request.WithUser(r.Context(), model.User{ID: "user1", Libraries: []model.Library{{ID: 1}}})
			return r.WithContext(ctx)
		}

		It("omits coverArt and imageUrl for a known-absent artist", func() {
			mockArtistRepo.SetData(model.Artists{
				{ID: "ar-1", Name: "Absent Artist", ItemImage: model.ItemImage{ImageAbsent: true}},
			})
			resp, err := router.Search2(newSearchRequest())
			Expect(err).ToNot(HaveOccurred())
			Expect(resp.SearchResult2.Artist).To(HaveLen(1))
			Expect(resp.SearchResult2.Artist[0].CoverArt).To(BeEmpty())
			Expect(resp.SearchResult2.Artist[0].ArtistImageUrl).To(BeEmpty())
		})

		It("emits coverArt and imageUrl for an unresolved artist", func() {
			mockArtistRepo.SetData(model.Artists{{ID: "ar-1", Name: "Unresolved Artist"}})
			resp, err := router.Search2(newSearchRequest())
			Expect(err).ToNot(HaveOccurred())
			Expect(resp.SearchResult2.Artist).To(HaveLen(1))
			Expect(resp.SearchResult2.Artist[0].CoverArt).To(Equal("ar-ar-1"))
			Expect(resp.SearchResult2.Artist[0].ArtistImageUrl).ToNot(BeEmpty())
		})
	})

	Describe("virtual search triggers", func() {
		var stub *stubSubsonicVirtualService

		BeforeEach(func() {
			stub = &stubSubsonicVirtualService{
				enabled: true,
				vlibID:  2,
				result:  model.MediaFiles{{ID: "vm-1", Title: "晴天 (Online)", LibraryID: 2}},
			}
			router = New(ds, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, stub)
		})

		It("forces virtual search for explicit suffix '！', prefix '@', and virtual-only musicFolderId", func() {
			mockMediaFileRepo.SetData(model.MediaFiles{{ID: "local-1", Title: "晴天", LibraryID: 1}})
			libs := []model.Library{{ID: 1, Name: "Music"}, {ID: 2, Name: "Online Virtual"}}

			runSearch3 := func(params ...string) {
				stub.called = false
				stub.lastQuery = ""
				stub.lastForce = false
				r := newGetRequest(params...)
				ctx := request.WithUser(r.Context(), model.User{ID: "u1", Libraries: libs})
				resp, err := router.Search3(r.WithContext(ctx))
				Expect(err).ToNot(HaveOccurred())
				Expect(resp.SearchResult3).ToNot(BeNil())
			}

			// Explicit '！' strips trigger and forces virtual search
			runSearch3("query=晴天！*")
			Expect(stub.called).To(BeTrue())
			Expect(stub.lastQuery).To(Equal("晴天"))
			Expect(stub.lastForce).To(BeTrue())

			// Explicit '@' strips trigger and forces virtual search
			runSearch3("query=@晴天")
			Expect(stub.called).To(BeTrue())
			Expect(stub.lastQuery).To(Equal("晴天"))
			Expect(stub.lastForce).To(BeTrue())

			// Virtual-only musicFolderId=2 forces virtual search even with plain keyword
			runSearch3("query=晴天", "musicFolderId=2")
			Expect(stub.called).To(BeTrue())
			Expect(stub.lastQuery).To(Equal("晴天"))
			Expect(stub.lastForce).To(BeTrue())

			// Regular-only musicFolderId=1 never invokes virtual service
			runSearch3("query=晴天！", "musicFolderId=1")
			Expect(stub.called).To(BeFalse())

			// Trailing space ("晴天 ") forces virtual search; with default AdaptClientFilter=false titles stay unmodified
			DeferCleanup(configtest.SetupConfig())
			Expect(conf.Server.Search.AdaptClientFilter).To(BeFalse())
			stub.called = false
			rSpaceRaw := newGetRequest("query=晴天%20")
			ctxSpaceRaw := request.WithUser(rSpaceRaw.Context(), model.User{ID: "u1", Libraries: libs})
			respSpaceRaw, err := router.Search3(rSpaceRaw.WithContext(ctxSpaceRaw))
			Expect(err).ToNot(HaveOccurred())
			Expect(stub.called).To(BeTrue())
			Expect(stub.lastQuery).To(Equal("晴天"))
			Expect(stub.lastForce).To(BeTrue())
			Expect(respSpaceRaw.SearchResult3.Song).To(ContainElement(HaveField("Title", "晴天 (Online)")))
			Expect(respSpaceRaw.SearchResult3.Song).To(ContainElement(HaveField("Title", "晴天")))

			// With AdaptClientFilter=true, trailing space adapts returned titles to contain "晴天 "
			conf.Server.Search.AdaptClientFilter = true
			stub.called = false
			rSpace := newGetRequest("query=晴天%20")
			ctxSpace := request.WithUser(rSpace.Context(), model.User{ID: "u1", Libraries: libs})
			respSpace, err := router.Search3(rSpace.WithContext(ctxSpace))
			Expect(err).ToNot(HaveOccurred())
			Expect(stub.called).To(BeTrue())
			Expect(stub.lastQuery).To(Equal("晴天"))
			Expect(stub.lastForce).To(BeTrue())
			Expect(respSpace.SearchResult3.Song).To(HaveLen(2))
			for _, song := range respSpace.SearchResult3.Song {
				Expect(song.Title).To(ContainSubstring("晴天 "))
			}

			// HantWithHans cross-script adaptation on Search3 songs, albums, and artists (when AdaptClientFilter=true)
			conf.Server.Search.HantWithHans = true
			mockMediaFileRepo.SetData(model.MediaFiles{{ID: "h-1", Title: "愛情轉移", Artist: "陳奕迅", Album: "認了吧", LibraryID: 1}})
			mockAlbumRepo.SetData(model.Albums{{ID: "al-1", Name: "認了吧", AlbumArtist: "陳奕迅"}})
			mockArtistRepo.SetData(model.Artists{{ID: "ar-1", Name: "陳奕迅"}})
			stub.enabled = false
			rHant := newGetRequest("query=爱情转移")
			ctxHant := request.WithUser(rHant.Context(), model.User{ID: "u1", Libraries: libs})
			respHant, err := router.Search3(rHant.WithContext(ctxHant))
			Expect(err).ToNot(HaveOccurred())
			Expect(respHant.SearchResult3.Song[0].Title).To(Equal("愛情轉移 [爱情转移]"))
			Expect(respHant.SearchResult3.Album[0].Name).To(Equal("認了吧 [爱情转移]"))
			Expect(respHant.SearchResult3.Artist[0].Name).To(Equal("陳奕迅 [爱情转移]"))

			// Disabling AdaptClientFilter leaves Search3 HantWithHans metadata unmodified
			conf.Server.Search.AdaptClientFilter = false
			respHantRaw, err := router.Search3(rHant.WithContext(ctxHant))
			Expect(err).ToNot(HaveOccurred())
			Expect(respHantRaw.SearchResult3.Song[0].Title).To(Equal("愛情轉移"))
			Expect(respHantRaw.SearchResult3.Album[0].Name).To(Equal("認了吧"))
			Expect(respHantRaw.SearchResult3.Artist[0].Name).To(Equal("陳奕迅"))
		})
	})
})

type stubSubsonicVirtualService struct {
	enabled   bool
	vlibID    int
	result    model.MediaFiles
	called    bool
	lastQuery string
	lastForce bool
}

func (s *stubSubsonicVirtualService) Enabled() bool { return s.enabled }
func (s *stubSubsonicVirtualService) EnsureLibrary(context.Context) (*model.Library, error) {
	return &model.Library{ID: s.vlibID, Name: "Online Virtual"}, nil
}
func (s *stubSubsonicVirtualService) VirtualLibraryID(ctx context.Context) (int, bool) {
	Expect(ctx.Err()).ToNot(HaveOccurred())
	return s.vlibID, s.vlibID > 0
}
func (s *stubSubsonicVirtualService) SearchIfNeeded(ctx context.Context, query string, _ int, local model.MediaFiles, _ int, force bool) (model.MediaFiles, bool, error) {
	Expect(ctx.Err()).ToNot(HaveOccurred())
	s.called = true
	s.lastQuery = query
	s.lastForce = force
	if force || len(local) == 0 {
		out := append(model.MediaFiles{}, s.result...)
		out = append(out, local...)
		return out, true, nil
	}
	return local, false, nil
}
func (s *stubSubsonicVirtualService) EnsureCached(context.Context, *model.MediaFile) error {
	return nil
}
func (s *stubSubsonicVirtualService) FetchCover(context.Context, string) (io.ReadCloser, error) {
	return nil, model.ErrNotFound
}
func (s *stubSubsonicVirtualService) Stats(context.Context) (*model.VirtualStats, error) {
	return &model.VirtualStats{}, nil
}
func (s *stubSubsonicVirtualService) CleanCache(context.Context, string, int) (*virtualsvc.CleanResult, error) {
	return &virtualsvc.CleanResult{}, nil
}
func (s *stubSubsonicVirtualService) CleanUnusedTracks(context.Context, int) (*virtualsvc.CleanResult, error) {
	return &virtualsvc.CleanResult{}, nil
}
func (s *stubSubsonicVirtualService) ListPromotionCandidates(context.Context, int, int) (model.VirtualMediaCandidates, error) {
	return nil, nil
}
func (s *stubSubsonicVirtualService) DismissPromotion(context.Context, string) error { return nil }
func (s *stubSubsonicVirtualService) ApprovePromotions(context.Context, virtualsvc.PromoteRequest) ([]virtualsvc.PromoteResult, error) {
	return nil, nil
}
