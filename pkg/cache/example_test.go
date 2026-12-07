package cache_test

import (
	"context"
	"fmt"
	"time"

	"minigo/pkg/cache"
)

// The same code works with an injected Redis cache. Include the owner and data
// version in keys; invalidate only after the source transaction has committed.
func ExampleLoader_invalidation() {
	store, err := cache.NewMemory(cache.MemoryOptions{MaxEntries: 100})
	if err != nil {
		panic(err)
	}
	loader, err := cache.NewLoader(store, cache.LoaderOptions{Timeout: time.Second})
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	key := "catalog:v1:owner:42:item:7"
	sourceValue := "original"
	loads := 0
	load := func(context.Context) ([]byte, error) {
		loads++
		return []byte(sourceValue), nil
	}
	get := func() string {
		value, err := loader.Get(ctx, key, time.Minute, load)
		if err != nil {
			panic(err)
		}
		return string(value)
	}

	fmt.Println(get())
	fmt.Println(get(), "source loads:", loads)
	// Simulate a committed source update, then invalidate the corresponding key.
	sourceValue = "updated"
	if err := store.Delete(ctx, key); err != nil {
		panic(err)
	}
	fmt.Println(get(), "source loads:", loads)

	// Output:
	// original
	// original source loads: 1
	// updated source loads: 2
}
