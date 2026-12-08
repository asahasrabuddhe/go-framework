package queue

import (
	"cmp"
	"context"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/schema"
)

// CreateTables creates the jobs, failed_jobs, job_batches, and job_batch_jobs
// tables used by the database queue driver, failed job tracking, and job
// batches. Register it directly in database/migrations/migrations.go:
//
//	{Name: "0001_01_01_000002_create_jobs_table", Run: queue.CreateTables}
//
// Table names follow DB_QUEUE_TABLE, DB_QUEUE_FAILED_TABLE, and
// cfg.Queue.Batches when configured.
func CreateTables(ctx context.Context) error {
	jobsTable, failedTable := "jobs", "failed_jobs"
	batchesTable, batchJobsTable := "job_batches", "job_batch_jobs"
	if app, ok := scope.Find[interface{ Config() *config.Config }](ctx); ok {
		cfg := app.Config().Queue
		if conn, ok := cfg.Connections["database"]; ok {
			jobsTable = cmp.Or(conn.Table, jobsTable)
		}
		failedTable = cmp.Or(cfg.Failed.Table, failedTable)
		batchesTable = cmp.Or(cfg.Batches.Table, batchesTable)
		batchJobsTable = cmp.Or(cfg.Batches.JobsTable, batchJobsTable)
	}

	err := schema.Create(ctx, jobsTable, func(table *schema.Blueprint) {
		table.ID()
		table.String("queue")
		table.LongText("payload")
		table.Integer("attempts").Default(0)
		table.Timestamp("reserved_at").Nullable()
		table.Timestamp("available_at")
		table.Timestamp("created_at")

		table.Index("queue", "id")
	})
	if err != nil {
		return err
	}

	err = schema.Create(ctx, failedTable, func(table *schema.Blueprint) {
		table.ID()
		table.String("job_id").Length(36).Unique()
		table.String("connection")
		table.String("queue")
		table.LongText("payload")
		table.LongText("error")
		table.Timestamp("failed_at")

		table.Index("connection", "queue", "failed_at")
	})
	if err != nil {
		return err
	}

	err = schema.Create(ctx, batchesTable, func(table *schema.Blueprint) {
		table.String("id").Length(36).Primary()
		table.String("name").Nullable()
		table.Integer("total_jobs")
		table.Integer("pending_jobs")
		table.Integer("failed_jobs")
		table.LongText("options")
		table.Timestamp("created_at")
		table.Timestamp("cancelled_at").Nullable()
		table.Timestamp("finished_at").Nullable()
	})
	if err != nil {
		return err
	}

	return schema.Create(ctx, batchJobsTable, func(table *schema.Blueprint) {
		table.String("batch_id").Length(36)
		table.String("job_id").Length(36)
		table.String("status").Length(16)
		table.Primary("batch_id", "job_id")
	})
}
