package virtual

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Client", func() {
	It("sends auth header, parses search tracks, downloads stream atomically, and fetches cover", func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Expect(r.Header.Get("Authorization")).To(Equal("Bearer secret-123"))
			switch r.URL.Path {
			case "/v1/search":
				Expect(r.URL.Query().Get("q")).To(Equal("青花"))
				Expect(r.URL.Query().Get("platform")).To(Equal("kuwo"))
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(searchResponse{
					Query:    "青花",
					Provider: "kuwo",
					Tracks: []ProviderTrack{
						{
							Provider:         "kuwo",
							ExternalID:       "1001",
							Title:            "青花",
							Artist:           "周传雄",
							Album:            "蓝色土耳其",
							Duration:         295,
							Format:           "mp3",
							BitRate:          320,
							AvailableFormats: []string{"mp3", "flac"},
							CoverURL:         "https://img.example/cover.jpg",
							SearchKeyword:    "青花",
						},
					},
				})
			case "/v1/stream/kuwo/1001":
				w.Header().Set("X-Virtual-Format", "flac")
				w.Header().Set("X-Virtual-Bitrate", "950")
				w.Header().Set("X-Virtual-Duration", "295")
				_, _ = w.Write([]byte("fLaC-audio-bytes"))
			case "/v1/cover/kuwo/1001":
				_, _ = w.Write([]byte("png-bytes"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		DeferCleanup(srv.Close)

		c := NewClient(
			func() string { return srv.URL },
			func() string { return "secret-123" },
			func() time.Duration { return 2 * time.Second },
			func() time.Duration { return 5 * time.Second },
		)

		tracks, err := c.Search(context.Background(), "青花", "kuwo", 1, 20)
		Expect(err).ToNot(HaveOccurred())
		Expect(tracks).To(HaveLen(1))
		Expect(tracks[0].ExternalID).To(Equal("1001"))

		dstPath := filepath.Join(GinkgoT().TempDir(), "kuwo", "1001.flac")
		dl, err := c.DownloadStream(context.Background(), "kuwo", "1001", "青花", "flac", dstPath)
		Expect(err).ToNot(HaveOccurred())
		Expect(dl.Format).To(Equal("flac"))
		Expect(dl.BitRate).To(Equal(950))
		Expect(dl.Size).To(Equal(int64(len("fLaC-audio-bytes"))))
		data, err := os.ReadFile(dstPath)
		Expect(err).ToNot(HaveOccurred())
		Expect(string(data)).To(Equal("fLaC-audio-bytes"))

		rc, err := c.FetchCover(context.Background(), "kuwo", "1001", "https://img.example/cover.jpg")
		Expect(err).ToNot(HaveOccurred())
		defer rc.Close()
		coverBytes, err := io.ReadAll(rc)
		Expect(err).ToNot(HaveOccurred())
		Expect(string(coverBytes)).To(Equal("png-bytes"))
	})

	It("cleans up temp file when provider returns empty stream", func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		DeferCleanup(srv.Close)

		c := NewClient(
			func() string { return srv.URL },
			func() string { return "" },
			func() time.Duration { return 2 * time.Second },
			func() time.Duration { return 2 * time.Second },
		)
		dir := GinkgoT().TempDir()
		dstPath := filepath.Join(dir, "empty.mp3")
		_, err := c.DownloadStream(context.Background(), "kuwo", "1", "q", "mp3", dstPath)
		Expect(err).To(HaveOccurred())
		Expect(dstPath).ToNot(BeAnExistingFile())
		entries, err := os.ReadDir(dir)
		Expect(err).ToNot(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
})
