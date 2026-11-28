package persistence

import (
	"sync"

	"github.com/longbridgeapp/opencc"
	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/log"
)

var (
	hanConvertersOnce sync.Once
	hanConverters     []*opencc.OpenCC
)

func getHanConverters() []*opencc.OpenCC {
	hanConvertersOnce.Do(func() {
		// s2t covers OpenCC standard Traditional, s2tw/s2hk cover Taiwan/HK variants (e.g. 台湾→台灣, 里面→裡面/裏面),
		// and t2s enables Traditional queries to match Simplified metadata.
		for _, mode := range []string{"s2t", "s2tw", "s2hk", "t2s"} {
			conv, err := opencc.New(mode)
			if err != nil {
				log.Warn("Failed to initialize OpenCC converter", "mode", mode, err)
				continue
			}
			hanConverters = append(hanConverters, conv)
		}
	})
	return hanConverters
}

// expandHanVariants returns deduplicated Simplified/Traditional Chinese variants of s
// when Search.HantWithHans is enabled and s contains CJK characters.
func expandHanVariants(s string) []string {
	if !conf.Server.Search.HantWithHans || !containsCJK(s) {
		return []string{s}
	}
	variants := []string{s}
	seen := map[string]struct{}{s: {}}
	for _, conv := range getHanConverters() {
		converted, err := conv.Convert(s)
		if err != nil {
			log.Warn("Failed to convert Chinese search term", "term", s, err)
			continue
		}
		if _, ok := seen[converted]; !ok {
			seen[converted] = struct{}{}
			variants = append(variants, converted)
		}
	}
	return variants
}
