package queue_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/queue"
)

const testJobsTable = "queuetest_jobs"

// eachDatabase runs test with a fresh jobs table on SQLite (file-backed so
// concurrent writers exercise real locking), and on PostgreSQL and MySQL when
// LARAVEL_TEST_POSTGRES_URL and LARAVEL_TEST_MYSQL_URL are set.
func eachDatabase(t *testing.T, test func(t *testing.T, conn *db.DB, driver *queue.DatabaseDriver)) {
	t.Helper()
	sqlitePath := filepath.Join(t.TempDir(), "queue.sqlite")
	for _, u := range []struct{ name, url string }{
		{"sqlite", "sqlite:" + sqlitePath},
		{"postgres", os.Getenv("LARAVEL_TEST_POSTGRES_URL")},
		{"mysql", os.Getenv("LARAVEL_TEST_MYSQL_URL")},
	} {
		t.Run(u.name, func(t *testing.T) {
			if u.url == "" {
				t.Skip("no database URL is set")
			}
			conn, err := db.Open(db.Config{URL: u.url}, sqlite.Driver, postgres.Driver, mysql.Driver)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })

			var create string
			switch conn.Dialect() {
			case db.Postgres:
				create = "create table " + testJobsTable + " (id bigserial primary key, queue varchar(255) not null, payload text not null, attempts integer not null default 0, reserved_at timestamp(6), available_at timestamp(6) not null, created_at timestamp(6) not null)"
			case db.MySQL, db.MariaDB:
				create = "create table " + testJobsTable + " (id bigint auto_increment primary key, queue varchar(255) not null, payload longtext not null, attempts int not null default 0, reserved_at datetime(6) null, available_at datetime(6) not null, created_at datetime(6) not null, index queuetest_jobs_queue_id_index (queue, id))"
			default:
				create = "create table " + testJobsTable + " (id integer primary key autoincrement, queue varchar(255) not null, payload text not null, attempts integer not null default 0, reserved_at datetime, available_at datetime not null, created_at datetime not null)"
			}
			for _, statement := range []string{"drop table if exists " + testJobsTable, create} {
				if _, err := conn.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}

			test(t, conn, queue.NewDatabaseDriver(conn, testJobsTable))
		})
	}
}

func TestDatabaseDriverReservesInOrderHandlesDelaysReleasesAndConcurrency(t *testing.T) {
	eachDatabase(t, func(t *testing.T, conn *db.DB, driver *queue.DatabaseDriver) {
		ctx := t.Context()

		if err := driver.Push(ctx, "second", []byte("c"), 0); err != nil {
			t.Fatal(err)
		}
		if err := driver.PushBulk(ctx, "first", [][]byte{[]byte("a"), []byte("b")}); err != nil {
			t.Fatal(err)
		}
		if err := driver.Push(ctx, "first", []byte("later"), time.Hour); err != nil {
			t.Fatal(err)
		}

		sizes, err := driver.Sizes(ctx, "first")
		if err != nil {
			t.Fatal(err)
		}
		if sizes.Pending != 2 || sizes.Delayed != 1 || sizes.Reserved != 0 {
			t.Fatalf("Sizes = %+v, want 2 pending, 1 delayed, 0 reserved", sizes)
		}

		var got []string
		for _, wantQueue := range []string{"first", "first", "second"} {
			job, err := driver.Reserve(ctx, []string{"first", "second"})
			if err != nil {
				t.Fatal(err)
			}
			if job == nil || job.Queue() != wantQueue || job.Attempts() != 1 {
				t.Fatalf("Reserve returned %v, want queue %q attempt 1", job, wantQueue)
			}
			got = append(got, string(job.Payload()))
			if ok, err := job.Delete(ctx); !ok || err != nil {
				t.Fatalf("Delete returned %t, %v, want true", ok, err)
			}
		}
		if !slices.Equal(got, []string{"a", "b", "c"}) {
			t.Fatalf("reserved payloads = %q, want [a b c]", got)
		}

		empty, err := driver.Reserve(ctx, []string{"first", "second"})
		if err != nil || empty != nil {
			t.Fatalf("Reserve on empty queues = %v, %v, want nil, nil", empty, err)
		}

		// Release increments attempts on the next reserve and invalidates the earlier reservation.
		if err := driver.Push(ctx, "retries", []byte("r"), 0); err != nil {
			t.Fatal(err)
		}
		stale, err := driver.Reserve(ctx, []string{"retries"})
		if err != nil || stale == nil {
			t.Fatalf("Reserve returned %v, %v", stale, err)
		}
		if ok, err := stale.Release(ctx, 0); !ok || err != nil {
			t.Fatalf("Release returned %t, %v", ok, err)
		}
		current, err := driver.Reserve(ctx, []string{"retries"})
		if err != nil || current == nil || current.Attempts() != 2 {
			t.Fatalf("second Reserve = %v, %v, want attempt 2", current, err)
		}
		if ok, err := stale.Delete(ctx); ok || err != nil {
			t.Fatalf("stale Delete = %t, %v, want false, nil", ok, err)
		}
		if ok, err := current.Renew(ctx); !ok || err != nil {
			t.Fatalf("current Renew = %t, %v, want true, nil", ok, err)
		}
		if ok, err := current.Delete(ctx); !ok || err != nil {
			t.Fatalf("current Delete = %t, %v, want true, nil", ok, err)
		}

		// A driver constructed without a fixed connection resolves the writer from ctx.
		ctxDriver := queue.NewDatabaseDriver(nil, testJobsTable)
		if err := ctxDriver.Push(conn.Context(ctx), "ctx", []byte("from-ctx"), 0); err != nil {
			t.Fatal(err)
		}
		ctxJob, err := ctxDriver.Reserve(conn.Context(ctx), []string{"ctx"})
		if err != nil || ctxJob == nil || string(ctxJob.Payload()) != "from-ctx" {
			t.Fatalf("Reserve with nil conn = %v, %v, want from-ctx", ctxJob, err)
		}
		if ok, err := ctxJob.Delete(conn.Context(ctx)); !ok || err != nil {
			t.Fatalf("Delete with nil conn = %t, %v", ok, err)
		}

		// Concurrent workers each claim distinct jobs with no duplicates or lost jobs.
		const total = 40
		for i := range total {
			if err := driver.Push(ctx, "race", []byte(fmt.Sprint(i)), 0); err != nil {
				t.Fatal(err)
			}
		}
		var (
			mu      sync.Mutex
			claimed []string
			wg      sync.WaitGroup
		)
		for range 8 {
			wg.Go(func() {
				for {
					job, err := driver.Reserve(ctx, []string{"race"})
					if err != nil {
						t.Error(err)
						return
					}
					if job == nil {
						return
					}
					if ok, err := job.Delete(ctx); !ok || err != nil {
						t.Errorf("Delete = %t, %v, want true", ok, err)
					}
					mu.Lock()
					claimed = append(claimed, string(job.Payload()))
					mu.Unlock()
				}
			})
		}
		wg.Wait()

		slices.Sort(claimed)
		if len(claimed) != total || len(slices.Compact(claimed)) != total {
			t.Fatalf("workers claimed %d jobs (%q), want %d unique jobs", len(claimed), claimed, total)
		}
	})
}

func TestDatabaseDriverSkipsLockedJobs(t *testing.T) {
	eachDatabase(t, func(t *testing.T, conn *db.DB, driver *queue.DatabaseDriver) {
		if conn.Dialect() == db.SQLite {
			t.Skip("SQLite has no row-level SKIP LOCKED")
		}

		ctx := t.Context()
		if err := driver.Push(ctx, "locked", []byte("first"), 0); err != nil {
			t.Fatal(err)
		}
		if err := driver.Push(ctx, "locked", []byte("second"), 0); err != nil {
			t.Fatal(err)
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rolledBack := false
		defer func() {
			if !rolledBack {
				_ = tx.Rollback(context.WithoutCancel(ctx))
			}
		}()

		locked, err := db.Table(testJobsTable).On(tx).
			Select("id").
			Where("queue", "=", "locked").
			OrderBy("id").
			Limit(1).
			LockForUpdate().
			Get[int64](ctx)
		if err != nil || len(locked) != 1 {
			t.Fatalf("LockForUpdate returned %v, %v, want 1 row", locked, err)
		}

		// With SKIP LOCKED, Reserve skips the row held by tx and immediately claims the second job.
		reserveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		job, err := driver.Reserve(reserveCtx, []string{"locked"})
		if err != nil {
			t.Fatalf("Reserve while first row is locked failed: %v", err)
		}
		if job == nil || string(job.Payload()) != "second" || job.Attempts() != 1 {
			t.Fatalf("Reserve returned %v, want second job on attempt 1", job)
		}

		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		rolledBack = true

		first, err := driver.Reserve(ctx, []string{"locked"})
		if err != nil || first == nil || string(first.Payload()) != "first" || first.Attempts() != 1 {
			t.Fatalf("Reserve after unlock returned %v, %v, want first job on attempt 1", first, err)
		}
	})
}
