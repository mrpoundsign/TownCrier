package translate

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func TestTranslationCacheConcurrentReadWriteClearRace(t *testing.T) {
	diskPath := filepath.Join(t.TempDir(), "translations.json")
	cache := NewTranslationCache(diskPath)

	var wg sync.WaitGroup
	wg.Add(5)

	for w := range 3 {
		go func(worker int) {
			defer wg.Done()
			for i := range 40 {
				src := fmt.Sprintf("hola amigo %d", i%15)
				dst := fmt.Sprintf("hello friend %d", i%15)
				_ = cache.Store("en", src, dst, "es", fmt.Sprintf("prov-%d", worker))
				_, _ = cache.Lookup("en", src)
				_, _ = cache.Peek("en", src)
			}
		}(w)
	}

	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = cache.Stats()
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 10 {
			if i%5 == 4 {
				_ = cache.Clear()
			}
			cache.SetDiskPath(diskPath)
		}
	}()

	wg.Wait()
}
