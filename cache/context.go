package cache

import (
	"context"
	"time"

	"go.laravel.com/internal/scope"
)

// application is what package cache reads from the application that a
// context carries.
type application interface {
	Cache() *Cache
}

// from returns the cache of the application that ctx carries. function
// names the exported function that needed it, for the panic.
func from(ctx context.Context, function string) *Cache {
	return scope.Get[application](ctx, function).Cache()
}

// From returns the default [*Cache] configured by CACHE_STORE on the
// application in ctx. From panics if ctx does not carry an application scope.
func From(ctx context.Context) *Cache {
	return from(ctx, "cache.From")
}

// named resolves the named cache store from the application in ctx.
func named(ctx context.Context, name string) *Cache {
	stores := scope.Get[interface {
		NamedCache(name string) (*Cache, error)
	}](ctx, "cache.Use")
	c, err := stores.NamedCache(name)
	if err != nil {
		panic(err.Error())
	}

	return c
}

// Use returns a [*Cache] targeting the configured store named name, such as
// "database" when CACHE_STORE is "redis", or a custom store registered by a
// package:
//
//	total, err := cache.Use("database").Remember(r, "reports:total", time.Hour, countOrders)
//
// Each named store initializes once on first use, and naming the default store
// reaches the application's default [Cache]. Calling a method on the returned
// cache panics if its context does not carry an application scope, if no store
// with that name exists, or if the store cannot be initialized.
func Use(name string) *Cache {
	return &Cache{name: name}
}

// Memo returns a memoized view of the application's default [Cache] for the
// current request, job attempt, command, or test context, as described by
// [Cache.Memo]:
//
//	settings := cache.Memo()
//	theme, ok, err := settings.Get[string](r, "settings:theme")
//
// To memoize a different store, call [Cache.Memo] on [Use], such as
// cache.Use("database").Memo(). Reading through the returned cache panics if
// its context does not carry an application scope.
func Memo() *Cache {
	return &Cache{memo: true}
}

// Get reads key from the application's default cache and decodes it into T, as
// described by [Cache.Get]. It returns false when the key is missing or
// expired:
//
//	name, ok, err := cache.Get[string](r, "user:42:name")
//
// Get panics if ctx does not carry an application scope.
func Get[T any](ctx context.Context, key string) (T, bool, error) {
	return from(ctx, "cache.Get").Get[T](ctx, key)
}

// Many reads multiple keys from the application's default cache and decodes
// each found value into T, as described by [Cache.Many]:
//
//	names, err := cache.Many[string](r, "user:1:name", "user:2:name")
//
// Many panics if ctx does not carry an application scope.
func Many[T any](ctx context.Context, keys ...string) (map[string]T, error) {
	return from(ctx, "cache.Many").Many[T](ctx, keys...)
}

// Pull reads key from the application's default cache into T and deletes it,
// as described by [Cache.Pull]. Pull panics if ctx does not carry an
// application scope.
func Pull[T any](ctx context.Context, key string) (T, bool, error) {
	return from(ctx, "cache.Pull").Pull[T](ctx, key)
}

// Has reports whether key currently exists in the application's default cache.
// Has panics if ctx does not carry an application scope.
func Has(ctx context.Context, key string) (bool, error) {
	return from(ctx, "cache.Has").Has(ctx, key)
}

// Put stores value under key in the application's default cache for ttl, as
// described by [Cache.Put]:
//
//	err := cache.Put(r, "user:42:name", "Taylor", 10*time.Minute)
//
// Put panics if ctx does not carry an application scope.
func Put(ctx context.Context, key string, value any, ttl time.Duration) error {
	return from(ctx, "cache.Put").Put(ctx, key, value, ttl)
}

// PutMany stores each key-value pair in the application's default cache for
// ttl, as described by [Cache.PutMany]:
//
//	err := cache.PutMany(r, map[string]any{"user:1:name": "Taylor", "user:2:name": "Abigail"}, 10*time.Minute)
//
// PutMany panics if ctx does not carry an application scope.
func PutMany(ctx context.Context, values map[string]any, ttl time.Duration) error {
	return from(ctx, "cache.PutMany").PutMany(ctx, values, ttl)
}

// Add stores value under key in the application's default cache for ttl only
// if key does not exist, as described by [Cache.Add]. Add panics if ctx does
// not carry an application scope.
func Add(ctx context.Context, key string, value any, ttl time.Duration) (bool, error) {
	return from(ctx, "cache.Add").Add(ctx, key, value, ttl)
}

// CompareAndSwap atomically replaces key with value for ttl in the
// application's default cache only if its current value matches old, as
// described by [Cache.CompareAndSwap]. CompareAndSwap panics if ctx does not
// carry an application scope.
func CompareAndSwap(ctx context.Context, key string, old, value any, ttl time.Duration) (bool, error) {
	return from(ctx, "cache.CompareAndSwap").CompareAndSwap(ctx, key, old, value, ttl)
}

// Touch resets key's expiration to ttl from now in the application's default
// cache, as described by [Cache.Touch]. Touch panics if ctx does not carry an
// application scope.
func Touch(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return from(ctx, "cache.Touch").Touch(ctx, key, ttl)
}

// Increment atomically adds by to an existing integer value in the
// application's default cache, as described by [Cache.Increment]. Increment
// panics if ctx does not carry an application scope.
func Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	return from(ctx, "cache.Increment").Increment(ctx, key, by)
}

// IncrementOrAdd atomically adds by to an existing integer value in the
// application's default cache, or stores by for ttl if missing, as described
// by [Cache.IncrementOrAdd]:
//
//	hits, err := cache.IncrementOrAdd(r, "hits:"+r.IP(), 1, time.Minute)
//
// IncrementOrAdd panics if ctx does not carry an application scope.
func IncrementOrAdd(ctx context.Context, key string, by int64, ttl time.Duration) (int64, error) {
	return from(ctx, "cache.IncrementOrAdd").IncrementOrAdd(ctx, key, by, ttl)
}

// Remember returns key's value from the application's default cache, or calls
// fn and stores its result for ttl, as described by [Cache.Remember]:
//
//	titles, err := cache.Remember(r, "posts:titles", time.Hour, func(ctx context.Context) ([]string, error) {
//		return db.Table("posts").WhereNotNull("published_at").Pluck[string](ctx, "title")
//	})
//
// Remember panics if ctx does not carry an application scope.
func Remember[T any](ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	return from(ctx, "cache.Remember").Remember(ctx, key, ttl, fn)
}

// Flexible returns key's value from the application's default cache and
// refreshes it in the background once older than fresh, as described by
// [Cache.Flexible]:
//
//	posts, err := cache.Flexible(r, "posts:count", 5*time.Minute, 10*time.Minute, func(ctx context.Context) (int, error) {
//		return db.Table("posts").Count(ctx)
//	})
//
// Flexible panics if ctx does not carry an application scope.
func Flexible[T any](ctx context.Context, key string, fresh, stale time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	return from(ctx, "cache.Flexible").Flexible(ctx, key, fresh, stale, fn)
}

// Forget deletes key from the application's default cache. Forget panics if
// ctx does not carry an application scope.
func Forget(ctx context.Context, key string) error {
	return from(ctx, "cache.Forget").Forget(ctx, key)
}

// Flush removes every cached value from the application's default cache store,
// regardless of key prefix. Flush panics if ctx does not carry an application
// scope.
func Flush(ctx context.Context) error {
	return from(ctx, "cache.Flush").Flush(ctx)
}

// Lock returns a named [AtomicLock] on the application's default cache that
// expires after ttl once acquired, as described by [Cache.Lock]:
//
//	lock := cache.Lock("reports", 10*time.Second)
//	ok, err := lock.Acquire(r)
//	if err != nil {
//		return web.Fail(err)
//	}
//	if ok {
//		defer lock.Release(r)
//		// ...
//	}
//
// Lock panics if ttl is not positive. Calling methods on the returned lock
// panics if its context does not carry an application scope.
func Lock(name string, ttl time.Duration) *AtomicLock {
	return (&Cache{}).Lock(name, ttl)
}

// RestoreLock reconstructs a named [AtomicLock] held by owner on the
// application's default cache so another process can refresh or release it, as
// described by [Cache.RestoreLock]. Calling methods on the returned lock panics
// if its context does not carry an application scope.
func RestoreLock(name, owner string) *AtomicLock {
	return (&Cache{}).RestoreLock(name, owner)
}

// ForceReleaseLock deletes the named lock on the application's default cache
// regardless of who holds it. ForceReleaseLock panics if ctx does not carry an
// application scope.
func ForceReleaseLock(ctx context.Context, name string) error {
	return from(ctx, "cache.ForceReleaseLock").ForceReleaseLock(ctx, name)
}
