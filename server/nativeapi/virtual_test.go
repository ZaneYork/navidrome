package nativeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/conf/configtest"
	"github.com/navidrome/navidrome/consts"
	"github.com/navidrome/navidrome/core/auth"
	virtualsvc "github.com/navidrome/navidrome/core/virtual"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/server"
	"github.com/navidrome/navidrome/tests"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type mockVirtualService struct {
	enabled         bool
	stats           *model.VirtualStats
	cleanRes        *virtualsvc.CleanResult
	candidates      model.VirtualMediaCandidates
	promoteRes      []virtualsvc.PromoteResult
	searchRes       model.MediaFiles
	searchCalled    bool
	lastSearchQuery string
	lastSearchForce bool
	lastLocalCount  int
	lastClean       string
	lastDismiss     string
}

func (m *mockVirtualService) Enabled() bool { return m.enabled }
func (m *mockVirtualService) EnsureLibrary(context.Context) (*model.Library, error) {
	return &model.Library{ID: 2, Name: "Online Virtual"}, nil
}
func (m *mockVirtualService) VirtualLibraryID(context.Context) (int, bool) { return 2, true }
func (m *mockVirtualService) SearchIfNeeded(_ context.Context, query string, _ int, local model.MediaFiles, _ int, force bool) (model.MediaFiles, bool, error) {
	m.searchCalled = true
	m.lastSearchQuery = query
	m.lastSearchForce = force
	m.lastLocalCount = len(local)
	if (force || len(local) == 0) && len(m.searchRes) > 0 {
		out := append(model.MediaFiles{}, m.searchRes...)
		out = append(out, local...)
		return out, true, nil
	}
	return local, false, nil
}
func (m *mockVirtualService) EnsureCached(context.Context, *model.MediaFile) error { return nil }
func (m *mockVirtualService) FetchCover(context.Context, string) (io.ReadCloser, error) {
	return nil, model.ErrNotFound
}
func (m *mockVirtualService) Stats(context.Context) (*model.VirtualStats, error) {
	return m.stats, nil
}
func (m *mockVirtualService) CleanCache(_ context.Context, scope string, _ int) (*virtualsvc.CleanResult, error) {
	m.lastClean = scope
	return m.cleanRes, nil
}
func (m *mockVirtualService) CleanUnusedTracks(context.Context) (*virtualsvc.CleanResult, error) {
	m.lastClean = "unused"
	return m.cleanRes, nil
}
func (m *mockVirtualService) ListPromotionCandidates(context.Context, int, int) (model.VirtualMediaCandidates, error) {
	return m.candidates, nil
}
func (m *mockVirtualService) DismissPromotion(_ context.Context, mediaFileID string) error {
	m.lastDismiss = mediaFileID
	return nil
}
func (m *mockVirtualService) ApprovePromotions(context.Context, virtualsvc.PromoteRequest) ([]virtualsvc.PromoteResult, error) {
	return m.promoteRes, nil
}

var _ = Describe("Virtual Endpoints", func() {
	var (
		router      http.Handler
		ds          *tests.MockDataStore
		mockSvc     *mockVirtualService
		mfRepo      *tests.MockMediaFileRepo
		adminUser   model.User
		regularUser model.User
		adminToken  string
		userToken   string
	)

	BeforeEach(func() {
		DeferCleanup(configtest.SetupConfig())
		conf.Server.EnableSharing = false

		mfRepo = tests.CreateMockMediaFileRepo()
		userRepo := tests.CreateMockUserRepo()
		ds = &tests.MockDataStore{
			MockedMediaFile: mfRepo,
			MockedUser:      userRepo,
		}
		auth.Init(ds)

		adminUser = model.User{ID: "u1", UserName: "admin", Name: "Admin", IsAdmin: true, NewPassword: "pass"}
		regularUser = model.User{ID: "u2", UserName: "user", Name: "User", IsAdmin: false, NewPassword: "pass"}
		Expect(ds.User(GinkgoT().Context()).Put(&adminUser)).To(Succeed())
		Expect(ds.User(GinkgoT().Context()).Put(&regularUser)).To(Succeed())

		var err error
		adminToken, err = auth.CreateToken(&adminUser)
		Expect(err).ToNot(HaveOccurred())
		userToken, err = auth.CreateToken(&regularUser)
		Expect(err).ToNot(HaveOccurred())

		mockSvc = &mockVirtualService{
			enabled: true,
			stats: &model.VirtualStats{
				TotalTracks:         10,
				CachedBytes:         20480,
				PromotionCandidates: 2,
			},
			cleanRes: &virtualsvc.CleanResult{
				Scope:        "unreferenced",
				RemovedFiles: 3,
				FreedBytes:   10240,
			},
			candidates: model.VirtualMediaCandidates{
				{MediaFileID: "vm-1", Title: "青花", TotalPlayCount: 5},
			},
			promoteRes: []virtualsvc.PromoteResult{
				{OldMediaFileID: "vm-1", NewMediaFileID: "real-1", Status: "promoted"},
			},
		}
		nativeRouter := New(ds, nil, nil, nil, tests.NewMockLibraryService(), tests.NewMockUserService(), nil, nil, nil, nil, nil, mockSvc)
		router = server.JWTVerifier(nativeRouter)
	})

	It("allows admin to query stats, clean cache/tracks, list candidates, approve, and dismiss", func() {
		doReq := func(method, target string, body io.Reader) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(method, target, body)
			req.Header.Set(consts.UIAuthorizationHeader, "Bearer "+adminToken)
			router.ServeHTTP(w, req)
			return w
		}

		// GET /virtual/stats
		w := doReq(http.MethodGet, "/virtual/stats", nil)
		Expect(w.Code).To(Equal(http.StatusOK))
		var stats model.VirtualStats
		Expect(json.Unmarshal(w.Body.Bytes(), &stats)).To(Succeed())
		Expect(stats.TotalTracks).To(Equal(int64(10)))

		// DELETE /virtual/cache
		w = doReq(http.MethodDelete, "/virtual/cache?scope=unreferenced", nil)
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(mockSvc.lastClean).To(Equal("unreferenced"))

		// DELETE /virtual/tracks
		w = doReq(http.MethodDelete, "/virtual/tracks?scope=unused", nil)
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(mockSvc.lastClean).To(Equal("unused"))

		// GET /virtual/promotions/candidates
		w = doReq(http.MethodGet, "/virtual/promotions/candidates?minPlays=2", nil)
		Expect(w.Code).To(Equal(http.StatusOK))
		var cands model.VirtualMediaCandidates
		Expect(json.Unmarshal(w.Body.Bytes(), &cands)).To(Succeed())
		Expect(cands).To(HaveLen(1))

		// POST /virtual/promotions/approve
		w = doReq(http.MethodPost, "/virtual/promotions/approve", bytes.NewBufferString(`{"mediaFileIds":["vm-1"],"quality":"upgrade_flac"}`))
		Expect(w.Code).To(Equal(http.StatusOK))
		var prom []virtualsvc.PromoteResult
		Expect(json.Unmarshal(w.Body.Bytes(), &prom)).To(Succeed())
		Expect(prom).To(HaveLen(1))
		Expect(prom[0].Status).To(Equal("promoted"))

		// POST /virtual/promotions/dismiss
		w = doReq(http.MethodPost, "/virtual/promotions/dismiss", bytes.NewBufferString(`{"mediaFileId":"vm-2"}`))
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(mockSvc.lastDismiss).To(Equal("vm-2"))
	})

	It("rejects non-admin access to virtual management endpoints", func() {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/virtual/stats", nil)
		req.Header.Set(consts.UIAuthorizationHeader, "Bearer "+userToken)
		router.ServeHTTP(w, req)
		Expect(w.Code).To(Equal(http.StatusForbidden))
	})

	It("handles explicit triggers, soft trailing bang, and library filters on /song search", func() {
		mockSvc.searchRes = model.MediaFiles{{ID: "vm-99", Title: "晴天 (Online)", LibraryID: 2}}
		mfRepo.SetData(model.MediaFiles{
			{ID: "local-1", Title: "晴天", LibraryID: 1},
			{ID: "yeah-1", Title: "Yeah!", LibraryID: 1},
		})
		doSongReq := func(target string) *httptest.ResponseRecorder {
			mockSvc.searchCalled = false
			mockSvc.lastSearchQuery = ""
			mockSvc.lastSearchForce = false
			mockSvc.lastLocalCount = 0
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set(consts.UIAuthorizationHeader, "Bearer "+adminToken)
			router.ServeHTTP(w, req)
			return w
		}

		// Explicit suffix '！' strips trigger and forces virtual search + updates X-Total-Count.
		w := doSongReq("/song?title=%E6%99%B4%E5%A4%A9%EF%BC%81")
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(mockSvc.searchCalled).To(BeTrue())
		Expect(mockSvc.lastSearchQuery).To(Equal("晴天"))
		Expect(mockSvc.lastSearchForce).To(BeTrue())
		Expect(w.Header().Get("X-Total-Count")).To(Equal("3"))

		// Explicit prefix '@' strips trigger and forces virtual search.
		w = doSongReq("/song?title=%40%E6%99%B4%E5%A4%A9")
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(mockSvc.searchCalled).To(BeTrue())
		Expect(mockSvc.lastSearchQuery).To(Equal("晴天"))
		Expect(mockSvc.lastSearchForce).To(BeTrue())

		// Single trailing '!' with local hit does NOT force (Yeah! song protection).
		w = doSongReq("/song?title=Yeah!")
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(mockSvc.searchCalled).To(BeTrue())
		Expect(mockSvc.lastSearchForce).To(BeFalse())

		// Virtual-only library_id=2 forces virtual search even for plain keyword.
		w = doSongReq("/song?title=%E6%99%B4%E5%A4%A9&library_id=2")
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(mockSvc.searchCalled).To(BeTrue())
		Expect(mockSvc.lastSearchQuery).To(Equal("晴天"))
		Expect(mockSvc.lastSearchForce).To(BeTrue())

		// Regular-only library_id=1 never triggers virtual search.
		w = doSongReq("/song?title=%E6%99%B4%E5%A4%A9&library_id=1")
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(mockSvc.searchCalled).To(BeFalse())
	})
})
