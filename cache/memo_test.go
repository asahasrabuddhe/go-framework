package cache_test

import (
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// memoApp returns a test client whose cache keeps its values in own, so a
// test can write behind a memo's back.
func memoApp(t *testing.T, own cache.Store, routes laravel.Routes) (*laraveltest.Client, string) {
	t.Helper()
	cfg := laraveltest.Config()

	return laraveltest.New(t, laravel.Options{Config: cfg, Cache: own, Routes: routes}), cfg.Cache.Prefix
}

func TestAMemoRemembersReadsForTheRestOfItsUnitOfWork(t *testing.T) {
	own := cache.NewMemoryStore()
	client, prefix := memoApp(t, own, laravel.Routes{})
	ctx := client.Context()
	if err := cache.Put(ctx, "theme", "dark", time.Hour); err != nil {
		t.Fatal(err)
	}

	memo := cache.Memo()
	if got, ok, err := memo.Get[string](ctx, "theme"); got != "dark" || !ok || err != nil {
		t.Fatalf("the first read returned %q, %t, %v, want dark", got, ok, err)
	}
	if got, ok, _ := memo.Get[string](ctx, "missing"); ok {
		t.Fatalf("a missing key read %q", got)
	}

	// Writing behind the memo's back changes nothing it remembered, a hit
	// or a miss.
	if err := own.Put(ctx, prefix+"theme", []byte(`"light"`), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := own.Put(ctx, prefix+"missing", []byte(`"found"`), time.Hour); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := memo.Get[string](ctx, "theme"); got != "dark" {
		t.Errorf("the memo read %q again, want the remembered dark", got)
	}
	if has, _ := cache.Memo().Has(ctx, "missing"); has {
		t.Error("a second memo in the same unit of work didn't remember the miss")
	}
	if values, _ := memo.Many[string](ctx, "theme", "missing"); len(values) != 1 || values["theme"] != "dark" {
		t.Errorf("Many through the memo returned %v, want only the remembered theme", values)
	}

	// A write through the cache itself reaches the memo's next read.
	if err := cache.Put(ctx, "theme", "blue", time.Hour); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := memo.Get[string](ctx, "theme"); got != "blue" {
		t.Errorf("the memo read %q after a write, want the written blue", got)
	}
	if err := cache.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := memo.Get[string](ctx, "theme"); ok {
		t.Errorf("the memo read %q after a flush, want nothing", got)
	}

	// Another unit of work starts with an empty memo.
	if err := own.Put(ctx, prefix+"theme", []byte(`"green"`), time.Hour); err != nil {
		t.Fatal(err)
	}
	fresh := client.Context()
	if got, _, _ := cache.Memo().Get[string](fresh, "theme"); got != "green" {
		t.Errorf("a new context's memo read %q, want the store's green", got)
	}
}

func TestEachRequestHasAMemoOfItsOwn(t *testing.T) {
	own := cache.NewMemoryStore()
	prefix := laraveltest.Config().Cache.Prefix
	client, _ := memoApp(t, own, laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
		route.Get("/theme", func(r *web.Request) *web.Response {
			memo := cache.Memo()
			before, _, _ := memo.Get[string](r, "theme")
			_ = own.Put(r, prefix+"theme", []byte(`"`+before+`!"`), time.Hour)
			after, _, _ := memo.Get[string](r, "theme")

			return web.Text(before + " " + after)
		})
	}})
	if err := cache.Put(client.Context(), "theme", "dark", time.Hour); err != nil {
		t.Fatal(err)
	}

	client.Get("/api/theme").AssertOK().AssertSee("dark dark")
	client.Get("/api/theme").AssertOK().AssertSee("dark! dark!")
}

func TestAMemoNeedsTheApplicationsContext(t *testing.T) {
	defer func() {
		if message, _ := recover().(string); !strings.HasPrefix(message, "cache.Memo needs the application's context") {
			t.Errorf("reading through a memo with t.Context() panicked with %q, want a panic that names cache.Memo", message)
		}
	}()
	_, _, _ = cache.New(cache.NewMemoryStore(), "").Memo().Get[string](t.Context(), "theme")
}
