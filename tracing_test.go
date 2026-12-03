package laravel_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/httpclient"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mail/resend"
	"go.laravel.com/mail/ses"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/sms"
	"go.laravel.com/tracing"
	"go.laravel.com/web"
)

const (
	incomingTrace  = "4bf92f3577b34da6a3ce929d0e0e4736"
	incomingParent = "00f067aa0ba902b7"
)

// traced exports the application's spans to memory as each one ends.
func traced(options *laravel.Options) *tracetest.InMemoryExporter {
	exporter := tracetest.NewInMemoryExporter()
	options.TracerProvider = sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	return exporter
}

func spanNamed(t *testing.T, spans tracetest.SpanStubs, name string) tracetest.SpanStub {
	t.Helper()
	for _, span := range spans {
		if span.Name == name {
			return span
		}
	}
	names := make([]string, len(spans))
	for i, span := range spans {
		names[i] = span.Name
	}
	t.Fatalf("no span is named %q: the spans are %q", name, names)

	return tracetest.SpanStub{}
}

func attr(span tracetest.SpanStub, key string) attribute.Value {
	for _, kv := range span.Attributes {
		if string(kv.Key) == key {
			return kv.Value
		}
	}

	return attribute.Value{}
}

func assertChild(t *testing.T, child, parent tracetest.SpanStub) {
	t.Helper()
	if child.Parent.SpanID() != parent.SpanContext.SpanID() || child.SpanContext.TraceID() != parent.SpanContext.TraceID() {
		t.Errorf("the span %q's parent is %s, want %q's span %s", child.Name, child.Parent.SpanID(), parent.Name, parent.SpanContext.SpanID())
	}
}

func TestARequestIsASpanWithTheWorkItDoesInside(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	var sentTraceparent string
	options := laravel.Options{
		Config:  cfg,
		Drivers: databaseDrivers,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/posts/{post}", func(r *web.Request) *web.Response {
				ctx, span := tracing.Start(r.Context(), "LoadPost", attribute.String("post.id", r.PathValue("post")))
				title, err := db.From(r).SelectOne[string](ctx, "select ? as title", "a secret title")
				span.End()
				if err != nil {
					return web.Fail(err)
				}
				if _, _, err := cache.Get[string](r, "post:7"); err != nil {
					return web.Fail(err)
				}
				if _, err := httpclient.Get(r, "https://api.example.com/posts/7?key=secret"); err != nil {
					return web.Fail(err)
				}

				return web.Text(title)
			})
			route.Get("/down", func(r *web.Request) *web.Response { return web.Abort(http.StatusServiceUnavailable) })
		}},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)
	httpclienttest.New(client).Respond("api.example.com/*", httpclienttest.AnswerFunc(func(req *httpclienttest.Request) httpclienttest.Answer {
		sentTraceparent = req.Header.Get("traceparent")
		return httpclienttest.JSON(map[string]int{"likes": 3})
	}))

	client.WithHeader("traceparent", "00-"+incomingTrace+"-"+incomingParent+"-01").Get("/posts/7").AssertOK().AssertSee("a secret title")

	spans := exporter.GetSpans()
	request := spanNamed(t, spans, "GET /posts/{post}")
	if request.SpanKind != trace.SpanKindServer || request.SpanContext.TraceID().String() != incomingTrace || request.Parent.SpanID().String() != incomingParent || !request.Parent.IsRemote() {
		t.Errorf("the request's span is a %s span in trace %s under %s, want a server span continuing the incoming traceparent", request.SpanKind, request.SpanContext.TraceID(), request.Parent.SpanID())
	}
	if got := attr(request, "http.route").AsString(); got != "/posts/{post}" {
		t.Errorf("http.route is %q", got)
	}
	if got := attr(request, "http.response.status_code").AsInt64(); got != 200 || request.Status.Code == codes.Error {
		t.Errorf("the request's span has status code %d and status %v, want 200 and not failed", got, request.Status)
	}

	own := spanNamed(t, spans, "LoadPost")
	assertChild(t, own, request)
	if got := attr(own, "post.id").AsString(); got != "7" {
		t.Errorf("post.id is %q, want 7", got)
	}

	query := spanNamed(t, spans, "SELECT")
	assertChild(t, query, own)
	if got := attr(query, "db.query.text").AsString(); got != "select ? as title" {
		t.Errorf("db.query.text is %q, want the SQL with its placeholder", got)
	}
	if got := attr(query, "db.system.name").AsString(); got != "sqlite" {
		t.Errorf("db.system.name is %q, want sqlite", got)
	}
	if got := attr(query, "db.collection.name").AsString(); got != "" {
		t.Errorf("db.collection.name is %q, want omitted for tableless SELECT", got)
	}

	cached := spanNamed(t, spans, "cache.get")
	assertChild(t, cached, request)
	if attr(cached, "cache.hit").AsBool() || attr(cached, "cache.store").AsString() != "memory" {
		t.Errorf("the cache span's attributes are %v, want a miss in the memory store", cached.Attributes)
	}

	outgoing := spanNamed(t, spans, "GET")
	assertChild(t, outgoing, request)
	if outgoing.SpanKind != trace.SpanKindClient || attr(outgoing, "url.full").AsString() != "https://api.example.com/posts/7?key=REDACTED" || attr(outgoing, "server.port").AsInt64() != 443 {
		t.Errorf("the outgoing request's span is %s with %v, want a client span with its query string's values redacted", outgoing.SpanKind, outgoing.Attributes)
	}
	if want := "00-" + incomingTrace + "-" + outgoing.SpanContext.SpanID().String() + "-01"; sentTraceparent != want {
		t.Errorf("the outgoing request sent traceparent %q, want %q", sentTraceparent, want)
	}

	for _, span := range spans {
		for _, kv := range span.Attributes {
			if strings.Contains(kv.Value.String(), "secret") {
				t.Errorf("the span %q records %s=%q", span.Name, kv.Key, kv.Value.String())
			}
		}
	}

	exporter.Reset()
	client.Get("/down").AssertStatus(http.StatusServiceUnavailable)
	client.Get("/missing").AssertNotFound()
	spans = exporter.GetSpans()
	if down := spanNamed(t, spans, "GET /down"); down.Status.Code != codes.Error || down.Parent.IsValid() {
		t.Errorf("the 503's span has status %v and parent %s, want a failed span starting its own trace", down.Status, down.Parent.SpanID())
	}
	if missing := spanNamed(t, spans, "GET"); missing.Status.Code == codes.Error {
		t.Error("the 404's span is marked as failed, want only a 5xx to fail it")
	}
}

type reportCommand struct {
	name string
	err  error
}

func (c *reportCommand) Name() string        { return c.name }
func (c *reportCommand) Description() string { return "" }
func (c *reportCommand) Run(ctx context.Context, _ *console.Console) error {
	_, span := tracing.Start(ctx, "Summarize")
	span.End()

	return c.err
}

type watchCommand struct{}

func (*watchCommand) Name() string        { return "feeds:watch" }
func (*watchCommand) Description() string { return "" }
func (*watchCommand) LongRunning() bool   { return true }
func (*watchCommand) Run(ctx context.Context, _ *console.Console) error {
	for range 2 {
		_, span := tracing.Start(ctx, "feeds:refresh")
		span.End()
	}

	return nil
}

func TestACommandIsASpanUnlessItIsLongRunning(t *testing.T) {
	options := laravel.Options{Commands: []laravel.Command{
		&reportCommand{name: "reports:generate"},
		&reportCommand{name: "reports:fail", err: errors.New("the report's data is missing")},
		&reportCommand{name: "reports:exit", err: console.Exit(3)},
		&watchCommand{},
	}}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Command("reports:generate").AssertSuccessful()
	client.Command("reports:fail").AssertFailed()
	client.Command("reports:exit").AssertExitCode(3)
	client.Command("feeds:watch").AssertSuccessful()

	spans := exporter.GetSpans()
	for _, want := range []struct {
		name   string
		code   int64
		status codes.Code
	}{
		{"reports:generate", 0, codes.Unset},
		{"reports:fail", 1, codes.Error},
		{"reports:exit", 3, codes.Error},
	} {
		span := spanNamed(t, spans, want.name)
		if got := attr(span, "process.exit.code").AsInt64(); got != want.code || span.Status.Code != want.status {
			t.Errorf("%s's span has exit code %d and status %v, want %d and %v", want.name, got, span.Status.Code, want.code, want.status)
		}
	}
	if summaries := slices.DeleteFunc(slices.Clone(spans), func(s tracetest.SpanStub) bool { return s.Name != "Summarize" }); len(summaries) != 3 || summaries[0].Parent.SpanID() != spanNamed(t, spans, "reports:generate").SpanContext.SpanID() {
		t.Errorf("got %d Summarize spans, want one inside each command's span", len(summaries))
	}
	failed := spanNamed(t, spans, "reports:fail")
	var recordedFailure bool
	for _, event := range failed.Events {
		if event.Name == "the report's data is missing" {
			recordedFailure = true
		}
	}
	if !recordedFailure {
		t.Errorf("reports:fail span events = %v, want the command's reported error", failed.Events)
	}

	var refreshes []trace.TraceID
	for _, span := range spans {
		switch span.Name {
		case "feeds:watch":
			t.Error("the long-running command has a span, want none")
		case "feeds:refresh":
			if span.Parent.IsValid() {
				t.Errorf("a refresh's parent is %s, want it to start a trace", span.Parent.SpanID())
			}
			refreshes = append(refreshes, span.SpanContext.TraceID())
		}
	}
	if len(refreshes) != 2 || refreshes[0] == refreshes[1] {
		t.Errorf("the refreshes are in traces %v, want two traces of their own", refreshes)
	}
}

type backgroundCommand struct{}

func (*backgroundCommand) Name() string        { return "reports:mail" }
func (*backgroundCommand) Description() string { return "" }
func (*backgroundCommand) Run(ctx context.Context, _ *console.Console) error {
	laravel.Background(ctx, func(context.Context) error {
		return errors.New("the mail server is down")
	})

	return nil
}

func TestBackgroundWorkIsASpanInsideItsCaller(t *testing.T) {
	options := laravel.Options{Commands: []laravel.Command{&backgroundCommand{}}}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Command("reports:mail").AssertSuccessful()

	spans := exporter.GetSpans()
	background := spanNamed(t, spans, "background")
	assertChild(t, background, spanNamed(t, spans, "reports:mail"))
	if background.Status.Code != codes.Error || background.Status.Description != "the mail server is down" {
		t.Errorf("the background span's status is %v, want the work's error", background.Status)
	}
	if !slices.ContainsFunc(background.Events, func(e sdktrace.Event) bool { return e.Name == "the mail server is down" }) {
		t.Errorf("the background span's events are %v, want the reported error", background.Events)
	}
}

// tracedJob fails when Fail is set.
type tracedJob struct{ Fail bool }

func (j tracedJob) JobName() string { return "reports.build" }

func (j tracedJob) Handle(ctx context.Context) error {
	if j.Fail {
		return errors.New("the report couldn't be built")
	}

	return nil
}

func TestAJobContinuesTheTraceThatDispatchedIt(t *testing.T) {
	systems := map[string]string{"sqlite": "sqlite", "postgres": "postgresql", "mysql": "mysql"}
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		useQueueTables(t, cfg, conn)
		options := queueOptions(cfg)
		options.Jobs = []any{tracedJob{}}
		options.Routes.Web = func(route *routing.Router, _ *config.Config) {
			route.Post("/reports", func(r *web.Request) *web.Response {
				if _, err := queue.NewChain(tracedJob{}, tracedJob{Fail: true}).Dispatch(r); err != nil {
					return web.Fail(err)
				}

				return web.NoContent()
			})
		}
		exporter := traced(&options)
		client := laraveltest.New(t, options)

		client.Post("/reports", nil).AssertNoContent()
		client.Command("queue:work --stop-when-empty").AssertSuccessful()

		spans := exporter.GetSpans()
		request := spanNamed(t, spans, "POST /reports")
		insert := spanNamed(t, spans, "INSERT apptest_jobs")
		assertChild(t, insert, request)
		if got := attr(insert, "db.system.name").AsString(); got != systems[t.Name()[strings.LastIndex(t.Name(), "/")+1:]] {
			t.Errorf("db.system.name is %q", got)
		}
		if got := attr(insert, "db.operation.name").AsString(); got != "INSERT" {
			t.Errorf("db.operation.name is %q, want INSERT", got)
		}
		if got := attr(insert, "db.collection.name").AsString(); got != "apptest_jobs" {
			t.Errorf("db.collection.name is %q, want apptest_jobs", got)
		}

		var jobs []tracetest.SpanStub
		for _, span := range spans {
			switch {
			case span.Name == "reports.build":
				jobs = append(jobs, span)
			case span.Name != "INSERT apptest_jobs" && span.Name != "POST /reports":
				t.Errorf("the worker sent a span %q, want only the jobs' spans and the chain's insert", span.Name)
			}
		}
		if len(jobs) != 2 {
			t.Fatalf("got %d job spans, want one for each job in the chain", len(jobs))
		}
		assertChild(t, jobs[0], request)
		assertChild(t, jobs[1], jobs[0])
		if jobs[0].SpanKind != trace.SpanKindConsumer || attr(jobs[0], "messaging.system").AsString() != "database" || attr(jobs[0], "messaging.destination.name").AsString() != "default" || jobs[0].Status.Code == codes.Error {
			t.Errorf("the first job's span is %s with %v and status %v", jobs[0].SpanKind, jobs[0].Attributes, jobs[0].Status)
		}
		if jobs[1].Status.Code != codes.Error || jobs[1].Status.Description != "the report couldn't be built" {
			t.Errorf("the failing job's span has status %v, want its error", jobs[1].Status)
		}
		var recordedFailure bool
		for _, event := range jobs[1].Events {
			if event.Name == "the report couldn't be built" {
				recordedFailure = true
			}
		}
		if !recordedFailure {
			t.Errorf("the failing job's span events = %v, want its reported error", jobs[1].Events)
		}
	})
}

func TestTheOTLPExporterSendsSampledSpansWhenTheAppCloses(t *testing.T) {
	var mu sync.Mutex
	var exported []*collector.ExportTraceServiceRequest
	collectorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request collector.ExportTraceServiceRequest
		if r.URL.Path != "/v1/traces" || r.Header.Get("x-api-key") != "secret" || proto.Unmarshal(body, &request) != nil {
			t.Errorf("the exporter sent %s %s with x-api-key %q, want an OTLP export to /v1/traces with the configured header", r.Method, r.URL.Path, r.Header.Get("x-api-key"))
		}
		mu.Lock()
		exported = append(exported, &request)
		mu.Unlock()
	}))
	defer collectorServer.Close()

	env := config.NewEnv(map[string]string{
		"APP_NAME":                          "Storefront",
		"OTEL_EXPORTER_OTLP_ENDPOINT":       collectorServer.URL + "/",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS": "x-api-key=secret",
		"OTEL_RESOURCE_ATTRIBUTES":          "deployment.environment.name=production",
		"OTEL_TRACES_SAMPLER":               "parentbased_traceidratio",
		"OTEL_TRACES_SAMPLER_ARG":           "0",
	})
	cfg := laraveltest.Config()
	cfg.App.Name = "Storefront"
	cfg.Tracing = config.FromEnv(env).Tracing
	// The client closes its application, which exports the spans, when the
	// subtest ends.
	t.Run("requests", func(t *testing.T) {
		client := laraveltest.New(t, laravel.Options{Config: cfg, Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/", func(r *web.Request) *web.Response { return web.Text("home") })
		}}})

		client.Get("/").AssertOK()
		client.WithHeader("traceparent", "00-"+incomingTrace+"-"+incomingParent+"-01").Get("/").AssertOK()
	})

	mu.Lock()
	defer mu.Unlock()
	var traces []string
	var service, environment string
	for _, request := range exported {
		for _, resource := range request.ResourceSpans {
			for _, kv := range resource.Resource.Attributes {
				switch kv.Key {
				case "service.name":
					service = kv.Value.GetStringValue()
				case "deployment.environment.name":
					environment = kv.Value.GetStringValue()
				}
			}
			for _, scope := range resource.ScopeSpans {
				for _, span := range scope.Spans {
					traces = append(traces, trace.TraceID(span.TraceId).String())
				}
			}
		}
	}
	if !slices.Equal(traces, []string{incomingTrace}) {
		t.Errorf("exported spans in traces %q, want only the span that continued a sampled trace", traces)
	}
	if service != "Storefront" || environment != "production" {
		t.Errorf("exported under service %q in environment %q, want Storefront in production", service, environment)
	}
}

func TestAnApplicationWithoutAnExporterStartsNoSpans(t *testing.T) {
	var inside, own trace.SpanContext
	client := laraveltest.New(t, laravel.Options{Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Get("/", func(r *web.Request) *web.Response {
			inside = trace.SpanContextFromContext(r.Context())
			_, span := tracing.Start(r.Context(), "LoadPost")
			defer span.End()
			own = span.SpanContext()

			return web.Text("home")
		})
	}}})

	client.WithHeader("traceparent", "00-"+incomingTrace+"-"+incomingParent+"-01").Get("/").AssertOK()

	if inside.IsValid() || own.IsValid() {
		t.Errorf("the request's context holds span %v and tracing.Start returned %v, want no spans", inside, own)
	}
}

func TestJSONChannelsRecordSpanEventsOnce(t *testing.T) {
	t.Run("json only", func(t *testing.T) {
		cfg := laraveltest.Config()
		cfg.App.BasePath = t.TempDir()
		cfg.Log.Channels = []config.LogChannel{{Name: "daily", Level: slog.LevelInfo, Format: "json"}}

		options := laravel.Options{
			Config: cfg,
			Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/orders", func(r *web.Request) *web.Response {
					r.Report(errors.New("order failed"))
					return web.NoContent()
				})
			}},
		}
		exporter := traced(&options)
		app, err := laravel.New(options)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = app.Close() }()

		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/orders", nil))

		request := spanNamed(t, exporter.GetSpans(), "GET /orders")
		var count int
		for _, event := range request.Events {
			if event.Name == "order failed" {
				count++
			}
		}
		if count != 1 {
			t.Errorf("got %d 'order failed' span events, want 1 (events: %v)", count, request.Events)
		}
	})

	t.Run("mixed text and json channels with Options.LogHandler wrapping web.LogHandler", func(t *testing.T) {
		cfg := laraveltest.Config()
		cfg.App.BasePath = t.TempDir()
		cfg.Log.Channels = []config.LogChannel{
			{Name: "stderr", Level: slog.LevelError, Format: "text"},
			{Name: "daily", Level: slog.LevelInfo, Format: "json"},
		}

		var forwarded bool
		options := laravel.Options{
			Config: cfg,
			LogHandler: func(next slog.Handler, _ *config.Env) (slog.Handler, error) {
				extra := slog.NewTextHandler(io.Discard, &slog.HandlerOptions{
					Level: slog.LevelError,
					ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
						if a.Key == slog.MessageKey && a.Value.String() == "payment failed" {
							forwarded = true
						}
						return a
					},
				})
				return slog.NewMultiHandler(next, web.LogHandler(extra)), nil
			},
			Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/orders", func(r *web.Request) *web.Response {
					r.Report(errors.New("payment failed"))
					return web.NoContent()
				})
			}},
		}
		exporter := traced(&options)
		app, err := laravel.New(options)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = app.Close() }()

		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/orders", nil))

		if !forwarded {
			t.Fatal("extra LogHandler never received the error record")
		}
		request := spanNamed(t, exporter.GetSpans(), "GET /orders")
		var count int
		for _, event := range request.Events {
			if event.Name == "payment failed" {
				count++
			}
		}
		if count != 1 {
			t.Errorf("got %d 'payment failed' span events, want 1 (events: %v)", count, request.Events)
		}
	})

	t.Run("pre-attached With and WithGroup attributes appear on span events", func(t *testing.T) {
		exporter := tracetest.NewInMemoryExporter()
		provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		ctx, span := provider.Tracer("test").Start(context.Background(), "charge")

		logger := slog.New(web.LogHandler(slog.NewTextHandler(io.Discard, nil))).
			With("service", "shop").
			WithGroup("billing").
			With("currency", "usd")
		logger.InfoContext(ctx, "charged", "cents", 500)
		span.End()

		got := spanNamed(t, exporter.GetSpans(), "charge")
		if len(got.Events) != 1 {
			t.Fatalf("got %d events, want 1", len(got.Events))
		}
		attrs := map[string]string{}
		for _, kv := range got.Events[0].Attributes {
			attrs[string(kv.Key)] = kv.Value.AsString()
		}
		for key, want := range map[string]string{
			"level":            "INFO",
			"service":          "shop",
			"billing.currency": "usd",
			"billing.cents":    "500",
		} {
			if attrs[key] != want {
				t.Errorf("span event attribute %q = %q, want %q (all: %v)", key, attrs[key], want, attrs)
			}
		}
	})
}

func TestJSONLogLinesIncludeTraceAndSpanIDsWhenTracingIsActive(t *testing.T) {
	base := t.TempDir()
	cfg := laraveltest.Config()
	cfg.App.BasePath = base
	cfg.Log.Channels = []config.LogChannel{{Name: "daily", Level: slog.LevelInfo, Format: "json"}}

	options := laravel.Options{
		Config: cfg,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/orders", func(r *web.Request) *web.Response {
				r.Report(errors.New("traced failure"))
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	app, err := laravel.New(options)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://localhost/orders", nil)
	req.Header.Set("traceparent", "00-"+incomingTrace+"-"+incomingParent+"-01")
	app.ServeHTTP(httptest.NewRecorder(), req)
	requestSpan := spanNamed(t, exporter.GetSpans(), "GET /orders")
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	today := filepath.Join(base, "storage", "logs", "laravel-"+time.Now().Format(time.DateOnly)+".log")
	written, err := os.ReadFile(today)
	if err != nil {
		t.Fatal(err)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(written))), &entry); err != nil {
		t.Fatalf("invalid JSON %q: %v", written, err)
	}
	if entry["trace_id"] != incomingTrace || entry["span_id"] != requestSpan.SpanContext.SpanID().String() {
		t.Errorf("traced JSON line has trace_id=%v span_id=%v, want %s and %s",
			entry["trace_id"], entry["span_id"], incomingTrace, requestSpan.SpanContext.SpanID())
	}

	// Without tracing, JSON log lines omit trace_id and span_id.
	base2 := t.TempDir()
	cfg2 := laraveltest.Config()
	cfg2.App.BasePath = base2
	cfg2.Log.Channels = []config.LogChannel{{Name: "daily", Level: slog.LevelInfo, Format: "json"}}
	app2, err := laravel.New(laravel.Options{
		Config: cfg2,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/orders", func(r *web.Request) *web.Response {
				r.Report(errors.New("untraced failure"))
				return web.NoContent()
			})
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	app2.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/orders", nil))
	if err := app2.Close(); err != nil {
		t.Fatal(err)
	}
	written2, err := os.ReadFile(filepath.Join(base2, "storage", "logs", "laravel-"+time.Now().Format(time.DateOnly)+".log"))
	if err != nil {
		t.Fatal(err)
	}
	var entry2 map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(written2))), &entry2); err != nil {
		t.Fatalf("invalid JSON %q: %v", written2, err)
	}
	if _, ok := entry2["trace_id"]; ok {
		t.Errorf("untraced JSON line unexpectedly includes trace_id: %v", entry2)
	}
	if _, ok := entry2["span_id"]; ok {
		t.Errorf("untraced JSON line unexpectedly includes span_id: %v", entry2)
	}
}

func TestCustomHandlerWrappedWithWebLogHandlerIncludesTraceAndSpanIDs(t *testing.T) {
	var logs bytes.Buffer
	options := laravel.Options{
		Config: laraveltest.Config(),
		Logger: slog.New(web.LogHandler(slog.NewJSONHandler(&logs, nil))),
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/orders", func(r *web.Request) *web.Response {
				r.Report(errors.New("custom traced failure"))
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	app, err := laravel.New(options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	req := httptest.NewRequest(http.MethodGet, "http://localhost/orders", nil)
	req.Header.Set("traceparent", "00-"+incomingTrace+"-"+incomingParent+"-01")
	app.ServeHTTP(httptest.NewRecorder(), req)
	requestSpan := spanNamed(t, exporter.GetSpans(), "GET /orders")

	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &entry); err != nil {
		t.Fatalf("invalid JSON %q: %v", logs.String(), err)
	}
	if entry["trace_id"] != incomingTrace || entry["span_id"] != requestSpan.SpanContext.SpanID().String() {
		t.Errorf("traced custom handler line has trace_id=%v span_id=%v, want %s and %s",
			entry["trace_id"], entry["span_id"], incomingTrace, requestSpan.SpanContext.SpanID())
	}
}

type tracedMail struct{}

func (tracedMail) Build() mail.Message {
	return mail.Message{Subject: "Hello", Text: "Hi there"}
}

func TestPackageLogLevelsFilterSpanEvents(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Env = config.Production
	cfg.App.BasePath = t.TempDir()
	cfg.Database.URL = "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	cfg.Log.Level = slog.LevelInfo
	cfg.Log.Levels = map[string]slog.Level{"sms": slog.LevelDebug}
	cfg.Log.Channels = []config.LogChannel{{Name: "daily", Format: "json"}}

	options := laravel.Options{
		Config:  cfg,
		Drivers: databaseDrivers,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/orders", func(r *web.Request) *web.Response {
				if _, err := db.From(r).SelectOne[int](r, "select 1"); err != nil {
					return web.Fail(err)
				}
				if err := sms.To("+15555550199").Send(r, "hello"); err != nil {
					return web.Fail(err)
				}
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	app, err := laravel.New(options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/orders", nil))

	spans := exporter.GetSpans()
	request := spanNamed(t, spans, "GET /orders")
	for _, event := range request.Events {
		if event.Name == "query" || strings.HasPrefix(event.Name, "GET /orders") {
			t.Errorf("request span recorded suppressed debug log event %q (all: %v)", event.Name, request.Events)
		}
	}

	smsSpan := spanNamed(t, spans, "sms.send")
	var gotSMSSent bool
	for _, event := range smsSpan.Events {
		if event.Name == "SMS sent" {
			gotSMSSent = true
		}
	}
	if !gotSMSSent {
		t.Errorf("sms.send span events = %v, want SMS sent debug event enabled by sms=debug", smsSpan.Events)
	}
}

func TestCacheMailAndSMSLogsAttachToTheirSpans(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.BasePath = t.TempDir()
	cfg.Log.Level = slog.LevelDebug
	cfg.Log.Channels = []config.LogChannel{{Name: "daily", Format: "json"}}

	options := laravel.Options{
		Config: cfg,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/notify", func(r *web.Request) *web.Response {
				if err := cache.Put(r, "k", "v", time.Minute); err != nil {
					return web.Fail(err)
				}
				if _, _, err := cache.Get[string](r, "k"); err != nil {
					return web.Fail(err)
				}
				if err := cache.Forget(r, "k"); err != nil {
					return web.Fail(err)
				}
				if err := mail.To(mail.Address{Email: "user@example.com"}).Send(r, tracedMail{}); err != nil {
					return web.Fail(err)
				}
				if err := sms.To("+15555550199").Send(r, "hi"); err != nil {
					return web.Fail(err)
				}
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	app, err := laravel.New(options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/notify", nil))

	spans := exporter.GetSpans()
	for spanName, wantEvent := range map[string]string{
		"cache.put":    "cache written",
		"cache.get":    "cache hit",
		"cache.remove": "cache forgotten",
		"mail.send":    "mail sent",
		"sms.send":     "SMS sent",
	} {
		span := spanNamed(t, spans, spanName)
		var found bool
		for _, event := range span.Events {
			if event.Name == wantEvent {
				found = true
			}
		}
		if !found {
			t.Errorf("%s span events = %v, want %q", spanName, span.Events, wantEvent)
		}
	}
}

func TestHealthChecksAndTheReloadStreamAreNotSpans(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Debug = true
	options := laravel.Options{
		Config: cfg,
		Routes: laravel.Routes{Health: "/up", Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/orders", func(*web.Request) *web.Response { return web.NoContent() })
		}},
	}
	exporter := traced(&options)
	app, err := laravel.New(options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/up", nil))
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodHead, "/up", nil))
	reload, cancel := context.WithCancel(t.Context())
	cancel()
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(reload, http.MethodGet, "/_laravel/reload", nil))
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders", nil))

	var names []string
	for _, span := range exporter.GetSpans() {
		names = append(names, span.Name)
	}
	if !slices.Equal(names, []string{"GET /orders"}) {
		t.Errorf("the spans are %q, want only GET /orders", names)
	}
}

func TestAppContextAndTicksCarryTheTracer(t *testing.T) {
	options := laravel.Options{
		Config: laraveltest.Config(),
		Ticks: []laravel.Tick{{
			Name:  "flush-counts",
			Every: time.Hour,
			Run: func(ctx context.Context) error {
				_, span := tracing.Start(ctx, "flush-counts.run")
				span.End()
				return nil
			},
		}},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	_, directSpan := tracing.Start(client.Context(), "direct.work")
	directSpan.End()

	if err := client.Tick("flush-counts"); err != nil {
		t.Fatal(err)
	}

	spans := exporter.GetSpans()
	spanNamed(t, spans, "direct.work")
	tickSpan := spanNamed(t, spans, "flush-counts")
	runSpan := spanNamed(t, spans, "flush-counts.run")
	assertChild(t, runSpan, tickSpan)
}

func TestDatabaseSpansIncludeTableNames(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	options := laravel.Options{
		Config:  cfg,
		Drivers: databaseDrivers,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/orders", func(r *web.Request) *web.Response {
				d := db.From(r)
				if _, err := d.Exec(r, `create table "orders" ("id" integer primary key, "status" text)`); err != nil {
					return web.Fail(err)
				}
				if _, err := d.Exec(r, `insert into "orders" ("id", "status") values (?, ?)`, 1, "pending"); err != nil {
					return web.Fail(err)
				}
				if _, err := d.SelectOne[string](r, `select "status" from "orders" where "id" = ?`, 1); err != nil {
					return web.Fail(err)
				}
				if _, err := d.Exec(r, `update "orders" set "status" = ? where "id" = ?`, "paid", 1); err != nil {
					return web.Fail(err)
				}
				if _, err := d.Exec(r, `delete from "orders" where "id" = ?`, 1); err != nil {
					return web.Fail(err)
				}
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Get("/orders").AssertNoContent()

	spans := exporter.GetSpans()
	for _, want := range []struct {
		spanName string
		op       string
		table    string
	}{
		{"CREATE orders", "CREATE", "orders"},
		{"INSERT orders", "INSERT", "orders"},
		{"SELECT orders", "SELECT", "orders"},
		{"UPDATE orders", "UPDATE", "orders"},
		{"DELETE orders", "DELETE", "orders"},
	} {
		span := spanNamed(t, spans, want.spanName)
		if got := attr(span, "db.operation.name").AsString(); got != want.op {
			t.Errorf("%s: db.operation.name = %q, want %q", want.spanName, got, want.op)
		}
		if got := attr(span, "db.collection.name").AsString(); got != want.table {
			t.Errorf("%s: db.collection.name = %q, want %q", want.spanName, got, want.table)
		}
	}
}

// funcCommand is a command that runs run.
type funcCommand struct {
	name string
	run  func(ctx context.Context) error
}

func (c *funcCommand) Name() string                                      { return c.name }
func (c *funcCommand) Description() string                               { return "" }
func (c *funcCommand) Run(ctx context.Context, _ *console.Console) error { return c.run(ctx) }

func TestDatabaseSpansLastUntilTheRowsCloseAndCoverTransactions(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, _ *db.DB) {
		var read []int
		var rowErr, noRow error
		options := laravel.Options{
			Config:  cfg,
			Drivers: databaseDrivers,
			Commands: []laravel.Command{&funcCommand{name: "orders:scan", run: func(ctx context.Context) error {
				d := db.From(ctx)
				rows, err := d.QueryContext(ctx, "select 1 union all select 2")
				if err != nil {
					return err
				}
				for rows.Next() {
					var n int
					if err := rows.Scan(&n); err != nil {
						return err
					}
					read = append(read, n)
					time.Sleep(20 * time.Millisecond)
				}
				if err := rows.Close(); err != nil {
					return err
				}
				rowErr = d.QueryRowContext(ctx, "select * from missing_table").Scan(new(int))
				noRow = d.QueryRowContext(ctx, "select 1 from apptest_sessions where 1 = 0").Scan(new(int))

				tx, err := d.Begin(ctx)
				if err != nil {
					return err
				}
				if err := tx.Commit(ctx); err != nil {
					return err
				}
				tx, err = d.Begin(ctx)
				if err != nil {
					return err
				}
				return tx.Rollback(ctx)
			}}},
		}
		exporter := traced(&options)
		laraveltest.New(t, options).Command("orders:scan").AssertSuccessful()

		if !slices.Equal(read, []int{1, 2}) {
			t.Errorf("QueryContext read %v, want [1 2]", read)
		}
		if !errors.As(rowErr, new(*db.QueryError)) {
			t.Errorf("QueryRowContext on a missing table returned %v, want a *db.QueryError", rowErr)
		}
		if !errors.Is(noRow, sql.ErrNoRows) {
			t.Errorf("QueryRowContext without a row returned %v, want sql.ErrNoRows", noRow)
		}
		spans := exporter.GetSpans()
		command := spanNamed(t, spans, "orders:scan")
		var names []string
		for _, span := range spans {
			if span.Parent.SpanID() == command.SpanContext.SpanID() {
				names = append(names, span.Name)
			}
		}
		if want := []string{"SELECT", "SELECT missing_table", "SELECT apptest_sessions", "BEGIN", "COMMIT", "BEGIN", "ROLLBACK"}; !slices.Equal(names, want) {
			t.Errorf("the command's spans are %q, want %q", names, want)
		}
		if selected := spanNamed(t, spans, "SELECT"); selected.EndTime.Sub(selected.StartTime) < 40*time.Millisecond {
			t.Errorf("the QueryContext span lasted %s, want it to last until the rows closed, at least 40ms", selected.EndTime.Sub(selected.StartTime))
		}
		if missing := spanNamed(t, spans, "SELECT missing_table"); missing.Status.Code != codes.Error {
			t.Errorf("the failed QueryRowContext span's status is %v, want Error", missing.Status)
		}
	})
}

func TestScheduledTasksAndCommandEnvPropagation(t *testing.T) {
	options := laravel.Options{
		Config:   laraveltest.Config(),
		Commands: []laravel.Command{&reportCommand{name: "reports:generate"}},
		Schedule: func(_ context.Context, s *schedule.Schedule) {
			s.Command("reports:generate").EveryMinute()
			s.Call("cleanup", func(context.Context) error {
				return errors.New("cleanup failed")
			}).EveryMinute()
			s.Call("skipped-task", func(context.Context) error {
				return nil
			}).EveryMinute().When(func(context.Context) (bool, error) { return false, nil })
		},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Command("schedule:run").AssertFailed()

	spans := exporter.GetSpans()
	runSpan := spanNamed(t, spans, "schedule:run")
	cmdTask := spanNamed(t, spans, "reports:generate")
	// Both the scheduled task and the inner command share the name; verify parent-child linkage.
	var taskSpan, innerCmd tracetest.SpanStub
	var foundTask, foundCmd bool
	for _, s := range spans {
		if s.Name == "reports:generate" && s.Parent.SpanID() == runSpan.SpanContext.SpanID() {
			taskSpan, foundTask = s, true
		}
	}
	for _, s := range spans {
		if foundTask && s.Name == "reports:generate" && s.Parent.SpanID() == taskSpan.SpanContext.SpanID() {
			innerCmd, foundCmd = s, true
		}
	}
	if !foundTask || !foundCmd {
		t.Fatalf("expected reports:generate task under schedule:run and command under task, got %+v (first match %v)", spans, cmdTask.Name)
	}
	if innerCmd.SpanContext.TraceID() != runSpan.SpanContext.TraceID() {
		t.Errorf("command trace %s != schedule:run trace %s", innerCmd.SpanContext.TraceID(), runSpan.SpanContext.TraceID())
	}

	cleanup := spanNamed(t, spans, "cleanup")
	assertChild(t, cleanup, runSpan)
	if cleanup.Status.Code != codes.Error || cleanup.Status.Description != "cleanup failed" {
		t.Errorf("cleanup span status = %v, want error 'cleanup failed'", cleanup.Status)
	}
	for _, s := range spans {
		if s.Name == "skipped-task" {
			t.Errorf("skipped scheduled task unexpectedly emitted a span")
		}
	}

	// Console command reads TRACEPARENT from process env when started at root.
	exporter.Reset()
	t.Setenv("TRACEPARENT", "00-"+incomingTrace+"-"+incomingParent+"-01")
	client.Command("reports:generate").AssertSuccessful()
	envCmd := spanNamed(t, exporter.GetSpans(), "reports:generate")
	if envCmd.SpanContext.TraceID().String() != incomingTrace || envCmd.Parent.SpanID().String() != incomingParent || !envCmd.Parent.IsRemote() {
		t.Errorf("command did not continue TRACEPARENT from env: trace=%s parent=%s remote=%v", envCmd.SpanContext.TraceID(), envCmd.Parent.SpanID(), envCmd.Parent.IsRemote())
	}
}

type failingCacheStore struct{ cache.Store }

func (failingCacheStore) Get(context.Context, string) ([]byte, error) {
	return nil, errors.New("cache backend unreachable")
}

func TestCacheKeyStripsPrefixAndErrorOmitsHitAttribute(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Cache.Prefix = "app_prefix_"
	options := laravel.Options{
		Config: cfg,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/ok", func(r *web.Request) *web.Response {
				_ = cache.Put(r, "orders:1", "paid", time.Minute)
				_, _, _ = cache.Get[string](r, "orders:1")
				return web.NoContent()
			})
			route.Get("/err", func(r *web.Request) *web.Response {
				broken := cache.New(failingCacheStore{cache.NewMemoryStore()}, "app_prefix_")
				_, _, _ = broken.Get[string](r, "orders:2")
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Get("/ok").AssertNoContent()
	spans := exporter.GetSpans()
	getSpan := spanNamed(t, spans, "cache.get")
	if got := attr(getSpan, "cache.key").AsString(); got != "orders:1" {
		t.Errorf("cache.key = %q, want unprefixed orders:1", got)
	}
	if !attr(getSpan, "cache.hit").AsBool() {
		t.Errorf("cache.hit = false, want true")
	}

	exporter.Reset()
	client.Get("/err").AssertNoContent()
	errSpan := spanNamed(t, exporter.GetSpans(), "cache.get")
	if errSpan.Status.Code != codes.Error {
		t.Errorf("failed cache.get status = %v, want Error", errSpan.Status)
	}
	if slices.ContainsFunc(errSpan.Attributes, func(kv attribute.KeyValue) bool { return kv.Key == "cache.hit" }) {
		t.Errorf("failed cache.get unexpectedly set cache.hit = %v", attr(errSpan, "cache.hit"))
	}
}

func TestHTTPClientRetriesStreamingAndMethodNormalization(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Debug = true
	logger := slog.New(web.LogHandler(slog.NewTextHandler(io.Discard, nil)))
	options := laravel.Options{
		Config: cfg,
		Logger: logger,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/retry", func(r *web.Request) *web.Response {
				_, err := httpclient.Retry(3, time.Millisecond).Get(r, "https://api.example.com/flaky")
				if err != nil {
					return web.Fail(err)
				}
				return web.NoContent()
			})
			route.Get("/stream", func(r *web.Request) *web.Response {
				stream, err := httpclient.Stream(r, http.MethodGet, "https://api.example.com/events")
				if err != nil {
					return web.Fail(err)
				}
				body, err := io.ReadAll(stream.Body)
				_ = stream.Body.Close()
				if err != nil {
					return web.Fail(err)
				}
				return web.Text(string(body))
			})
			route.Get("/bg", func(r *web.Request) *web.Response {
				r.Background(func(ctx context.Context) error {
					logger.InfoContext(ctx, "background finished")
					return nil
				})
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)
	attempts := 0
	httpclienttest.New(client).
		Respond("api.example.com/flaky", httpclienttest.AnswerFunc(func(*httpclienttest.Request) httpclienttest.Answer {
			attempts++
			if attempts < 3 {
				return httpclienttest.Status(http.StatusBadGateway)
			}
			return httpclienttest.Text("ok")
		})).
		Respond("api.example.com/events", httpclienttest.Text("chunk1\nchunk2"))

	client.Get("/retry").AssertNoContent()
	var resends []int64
	for _, span := range exporter.GetSpans() {
		if span.Name == "GET" {
			resends = append(resends, attr(span, "http.request.resend_count").AsInt64())
		}
	}
	if !slices.Equal(resends, []int64{0, 1, 2}) {
		t.Errorf("the attempts' resend counts are %v, want a span for each of the three attempts", resends)
	}

	exporter.Reset()
	client.Get("/stream").AssertOK().AssertSee("chunk1")
	streamSpan := spanNamed(t, exporter.GetSpans(), "GET")
	if got := attr(streamSpan, "http.response.status_code").AsInt64(); got != 200 {
		t.Errorf("stream span status code = %d, want 200", got)
	}

	// Non-standard HTTP method normalizes to _OTHER and records original method.
	exporter.Reset()
	app, err := laravel.New(options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()
	req := httptest.NewRequest("PURGE", "http://localhost/missing", nil)
	app.ServeHTTP(httptest.NewRecorder(), req)
	purgeSpan := spanNamed(t, exporter.GetSpans(), "HTTP")
	if attr(purgeSpan, "http.request.method").AsString() != "_OTHER" || attr(purgeSpan, "http.request.method_original").AsString() != "PURGE" {
		t.Errorf("PURGE span attributes = %v, want _OTHER and PURGE", purgeSpan.Attributes)
	}

	// Background work gets a child span so logs after the response finishes attach to it.
	exporter.Reset()
	client.Get("/bg").AssertNoContent()
	// Wait briefly for background goroutine.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		for _, s := range exporter.GetSpans() {
			if s.Name == "background" {
				goto foundBg
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
foundBg:
	bgSpans := exporter.GetSpans()
	bgReq := spanNamed(t, bgSpans, "GET /bg")
	bg := spanNamed(t, bgSpans, "background")
	assertChild(t, bg, bgReq)
	var bgLogged bool
	for _, ev := range bg.Events {
		if ev.Name == "background finished" {
			bgLogged = true
		}
	}
	if !bgLogged {
		t.Errorf("background span events = %v, want 'background finished'", bg.Events)
	}
}

func TestProviderMessageIDsAreRecordedOnMailAndSMSSpans(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.SMS.Sender = "telnyx"
	cfg.SMS.From = "+15555550100"
	cfg.SMS.Telnyx.Key = "telnyx-key"
	cfg.Mail.FromAddress = "noreply@example.com"

	options := laravel.Options{
		Config: cfg,
		Mailers: map[string]mail.Transport{
			"resend": &resend.Transport{Key: "re_key"},
			"ses": ses.New(config.SES{
				Region:      "us-east-1",
				Credentials: config.AWSCredentials{AccessKeyID: "ak", SecretAccessKey: "sk"},
			}),
		},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Post("/notify", func(r *web.Request) *web.Response {
				if err := mail.Use("resend").To(mail.Address{Email: "a@example.com"}).Send(r, tracedMail{}); err != nil {
					return web.Fail(err)
				}
				if err := mail.Use("ses").To(mail.Address{Email: "a@example.com"}).Send(r, tracedMail{}); err != nil {
					return web.Fail(err)
				}
				if err := sms.To("+15555550199").Send(r, "hi"); err != nil {
					return web.Fail(err)
				}
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)
	httpclienttest.New(client).
		Respond("api.resend.com/emails", httpclienttest.JSON(map[string]any{"id": "re_msg_123"})).
		Respond("email.us-east-1.amazonaws.com/*", httpclienttest.JSON(map[string]any{"MessageId": "ses_msg_456"})).
		Respond("api.telnyx.com/*", httpclienttest.JSON(map[string]any{
			"data": map[string]any{"id": "telnyx_msg_789"},
		}))

	client.Post("/notify", nil).AssertNoContent()

	spans := exporter.GetSpans()
	var mailIDs []string
	for _, s := range spans {
		if s.Name == "mail.send" {
			mailIDs = append(mailIDs, attr(s, "mail.provider.message_id").AsString())
		}
	}
	if !slices.Equal(mailIDs, []string{"re_msg_123", "ses_msg_456"}) {
		t.Errorf("mail.provider.message_id values = %q, want [re_msg_123 ses_msg_456]", mailIDs)
	}
	smsSpan := spanNamed(t, spans, "sms.send")
	if got := attr(smsSpan, "sms.provider.message_id").AsString(); got != "telnyx_msg_789" {
		t.Errorf("sms.provider.message_id = %q, want telnyx_msg_789", got)
	}
}

func TestMailSendsAreSpansWithTheirHTTPRequestInside(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emails":
			_, _ = io.WriteString(w, `{"id":"re_msg_123"}`)
		case "/v2/email/outbound-emails":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"message":"Email address is not verified."}`)
		}
	}))
	defer provider.Close()

	options := laravel.Options{
		Config: laraveltest.Config(),
		Mailers: map[string]mail.Transport{
			"resend": &resend.Transport{Key: "re_key", Endpoint: provider.URL},
			"ses": ses.New(config.SES{
				Region:      "us-east-1",
				Credentials: config.AWSCredentials{AccessKeyID: "ak", SecretAccessKey: "sk"},
				Endpoint:    provider.URL,
			}),
		},
		Commands: []laravel.Command{&funcCommand{name: "mail:send", run: func(ctx context.Context) error {
			if err := mail.Use("resend").To(mail.Address{Email: "a@example.com"}).Send(ctx, tracedMail{}); err != nil {
				return err
			}
			if err := mail.Use("ses").To(mail.Address{Email: "a@example.com"}).Send(ctx, tracedMail{}); err == nil {
				return errors.New("SES accepted an email it rejected")
			}

			return nil
		}}},
	}
	exporter := traced(&options)
	laraveltest.New(t, options).Command("mail:send").AssertSuccessful()

	spans := exporter.GetSpans()
	var sends []tracetest.SpanStub
	for _, s := range spans {
		if s.Name == "mail.send" {
			sends = append(sends, s)
		}
	}
	if len(sends) != 2 {
		t.Fatalf("got %d mail.send spans, want 2", len(sends))
	}
	for i, want := range []struct {
		url    string
		status int64
	}{
		{provider.URL + "/emails", http.StatusOK},
		{provider.URL + "/v2/email/outbound-emails", http.StatusBadRequest},
	} {
		var post *tracetest.SpanStub
		for j := range spans {
			if spans[j].Parent.SpanID() == sends[i].SpanContext.SpanID() {
				post = &spans[j]
			}
		}
		if post == nil {
			t.Errorf("%s's mail.send span has no child, want its POST request", want.url)
			continue
		}
		if post.Name != "POST" || post.SpanKind != trace.SpanKindClient || attr(*post, "url.full").AsString() != want.url || attr(*post, "http.response.status_code").AsInt64() != want.status {
			t.Errorf("the mail.send span's child is %s %v to %s with status %d, want a POST client span to %s with %d", post.Name, post.SpanKind, attr(*post, "url.full").AsString(), attr(*post, "http.response.status_code").AsInt64(), want.url, want.status)
		}
	}
	if sends[1].Status.Code != codes.Error {
		t.Errorf("the rejected SES send's span has status %v, want Error", sends[1].Status)
	}
}

func TestDBQueryRowContextErrorsAndDebugLogAttachToDBSpan(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite://" + filepath.Join(t.TempDir(), "database.sqlite")
	cfg.Log.Level = slog.LevelDebug
	cfg.Log.Channels = []config.LogChannel{{Name: "daily", Format: "json"}}
	cfg.App.BasePath = t.TempDir()

	options := laravel.Options{
		Config:  cfg,
		Drivers: databaseDrivers,
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/check", func(r *web.Request) *web.Response {
				var n int
				_ = db.From(r).QueryRowContext(r, "select 1").Scan(&n)
				_ = db.From(r).QueryRowContext(r, "select * from missing_table").Scan(&n)
				return web.NoContent()
			})
		}},
	}
	exporter := traced(&options)
	app, err := laravel.New(options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()

	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/check", nil))

	spans := exporter.GetSpans()
	okQuery := spanNamed(t, spans, "SELECT")
	var hasQueryEvent bool
	for _, ev := range okQuery.Events {
		if ev.Name == "query" {
			hasQueryEvent = true
		}
	}
	if !hasQueryEvent {
		t.Errorf("SELECT span events = %v, want query debug log event attached to DB span", okQuery.Events)
	}

	badQuery := spanNamed(t, spans, "SELECT missing_table")
	if badQuery.Status.Code != codes.Error {
		t.Errorf("failed QueryRowContext span status = %v, want Error", badQuery.Status)
	}
}

func TestARedisJobNamesRedisAsItsMessagingSystem(t *testing.T) {
	url := os.Getenv("LARAVEL_TEST_REDIS_URL")
	if url == "" {
		t.Skip("LARAVEL_TEST_REDIS_URL isn't set")
	}
	cfg := laraveltest.Config()
	cfg.Redis.Connections = map[string]config.RedisConnection{"default": {URL: url, DB: 9}}
	cfg.Queue.Default = "redis"
	cfg.Queue.Connections = map[string]config.QueueConnection{
		"redis": {Driver: "redis", Connection: "default", Queue: "tracing-" + strings.ToLower(rand.Text())},
	}
	options := laravel.Options{Config: cfg, Jobs: []any{tracedJob{}}}
	options.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Post("/reports", func(r *web.Request) *web.Response {
			if _, err := queue.Dispatch(r, tracedJob{}); err != nil {
				return web.Fail(err)
			}

			return web.NoContent()
		})
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Post("/reports", nil).AssertNoContent()
	client.Command("queue:work redis --stop-when-empty").AssertSuccessful()

	job := spanNamed(t, exporter.GetSpans(), "reports.build")
	if got := attr(job, "messaging.system").AsString(); got != "redis" {
		t.Errorf("messaging.system is %q, want redis", got)
	}
}

func TestTracingStartAcceptsKeyValueArgs(t *testing.T) {
	options := laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/work", func(r *web.Request) *web.Response {
					_, span := tracing.Start(r, "CustomWork",
						"post.id", int64(42),
						"cached", true,
						"tags", []string{"go", "laravel"},
						slog.String("env", "test"),
					)
					span.End()
					return web.Text("ok")
				})
			},
		},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Get("/work").AssertOK()

	span := spanNamed(t, exporter.GetSpans(), "CustomWork")
	got := map[string]any{}
	for _, attr := range span.Attributes {
		got[string(attr.Key)] = attr.Value.AsInterface()
	}
	if got["post.id"] != int64(42) || got["cached"] != true || got["env"] != "test" {
		t.Errorf("span attributes = %#v, want post.id=42 cached=true env=test", got)
	}
	tags, _ := got["tags"].([]string)
	if !slices.Equal(tags, []string{"go", "laravel"}) {
		t.Errorf("span tags = %#v, want [go laravel]", got["tags"])
	}
}

type apiKey struct{ key string }

func (apiKey) LogValue() slog.Value { return slog.StringValue("[redacted]") }

func TestTracingStartResolvesLogValuersAndFlattensGroups(t *testing.T) {
	options := laravel.Options{
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/work", func(r *web.Request) *web.Response {
					_, span := tracing.Start(r, "CustomWork",
						"creds", apiKey{"sk_live_123"},
						slog.Any("other", apiKey{"sk_live_456"}),
						slog.Group("user", "id", 7, "key", apiKey{"sk_live_789"}),
						"big", uint64(1<<63),
						"small", uint64(5),
					)
					span.End()
					return web.Text("ok")
				})
			},
		},
	}
	exporter := traced(&options)
	client := laraveltest.New(t, options)

	client.Get("/work").AssertOK()

	span := spanNamed(t, exporter.GetSpans(), "CustomWork")
	got := map[string]any{}
	for _, attr := range span.Attributes {
		got[string(attr.Key)] = attr.Value.AsInterface()
	}
	want := map[string]any{
		"creds":    "[redacted]",
		"other":    "[redacted]",
		"user.id":  int64(7),
		"user.key": "[redacted]",
		"big":      "9223372036854775808",
		"small":    int64(5),
	}
	if !maps.Equal(got, want) {
		t.Errorf("span attributes = %#v, want %#v", got, want)
	}
}
