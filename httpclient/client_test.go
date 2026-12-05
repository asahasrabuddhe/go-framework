package httpclient_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/httpclient"
)

// echo starts a server that answers each request with its method, URL,
// chosen headers, and body.
func echo(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Seen", strings.Join([]string{
			r.Method,
			r.URL.RequestURI(),
			r.Header.Get("Authorization"),
			r.Header.Get("Content-Type"),
			r.Header.Get("User-Agent"),
			r.Header.Get("X-Tenant"),
		}, " | "))
		w.Write(body)
	}))
	t.Cleanup(server.Close)

	return server
}

func TestRequestsCarryTheirOptions(t *testing.T) {
	server := echo(t)
	api := httpclient.New(httpclient.Options{UserAgent: "Acme/1.0"}).BaseURL(server.URL+"/v1/").Token("secret").Header("X-Tenant", "acme")

	res, err := api.
		Query(url.Values{"page": {"2"}}).
		URLParameters("login", "../admin?x=1 #y").
		JSON(map[string]string{"name": "Taylor"}).
		Post(t.Context(), "/users/{login}/posts?sort=new")
	if err != nil {
		t.Fatal(err)
	}

	want := "POST | /v1/users/..%2Fadmin%3Fx%3D1%20%23y/posts?sort=new&page=2 | Bearer secret | application/json | Acme/1.0 | acme"
	if diff := cmp.Diff(want, res.Header.Get("X-Seen")); diff != "" {
		t.Errorf("request (-want +got):\n%s", diff)
	}
	if res.Text() != `{"name":"Taylor"}` {
		t.Errorf("body = %q", res.Text())
	}
}

func TestBaseURLsKeepTheirQueryString(t *testing.T) {
	server := echo(t)
	api := httpclient.New(httpclient.Options{}).BaseURL(server.URL + "/v1?key=secret").Query(url.Values{"page": {"2"}})

	res, err := api.Get(t.Context(), "/users?sort=new")
	if err != nil {
		t.Fatal(err)
	}

	if seen := res.Header.Get("X-Seen"); !strings.HasPrefix(seen, "GET | /v1/users?key=secret&sort=new&page=2 |") {
		t.Errorf("request = %q", seen)
	}
}

func TestOptionsLeaveTheTemplateAsItIs(t *testing.T) {
	server := echo(t)
	template := httpclient.New(httpclient.Options{}).BaseURL(server.URL).Query(url.Values{"a": {"1"}})
	_ = template.Query(url.Values{"a": {"2"}}).Header("X-Tenant", "acme").BasicAuth("taylor", "secret")

	res, err := template.Get(t.Context(), "/")
	if err != nil {
		t.Fatal(err)
	}

	if seen := res.Header.Get("X-Seen"); seen != "GET | /?a=1 |  |  | Laravel-Go |" {
		t.Errorf("the template changed: %q", seen)
	}
}

func TestInvalidOptionsFailTheRequest(t *testing.T) {
	client := httpclient.New(httpclient.Options{})
	tests := map[string]struct {
		client *httpclient.Client
		url    string
		want   string
	}{
		"header name":       {client.Header("bad name", "x"), "https://example.com", `"bad name" isn't a valid header name`},
		"relative URL":      {client, "/users", "isn't absolute, and the client has no base URL"},
		"scheme":            {client, "localhost:8000/users", "must start with http:// or https://"},
		"missing value":     {client.URLParameters("a", "1"), "https://example.com/{a}/{b}", "a {b} placeholder without a value"},
		"dot segment":       {client.URLParameters("login", ".."), "https://example.com/users/{login}", `the URL parameter login can't be ".."`},
		"unpaired":          {client.URLParameters("login"), "https://example.com", "names and values in pairs"},
		"attachment on raw": {client.JSON(1).Attach("f", httpclient.AttachData(nil, "a.txt")), "https://example.com", "files can't be attached to a JSON or raw body"},
		"file name":         {client.Attach("f", httpclient.AttachData(nil, "a\r\nb")), "https://example.com", "can't hold a line break"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := test.client.Get(t.Context(), test.url)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestReservedPlaceholdersKeepURLCharacters(t *testing.T) {
	server := echo(t)

	res, err := httpclient.New(httpclient.Options{}).URLParameters("endpoint", server.URL+"/docs", "page", "13.x").Get(t.Context(), "{+endpoint}/{page}")
	if err != nil {
		t.Fatal(err)
	}

	if seen := res.Header.Get("X-Seen"); !strings.HasPrefix(seen, "GET | /docs/13.x |") {
		t.Errorf("request = %q", seen)
	}
}

func TestFormsFilesAndMultipart(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "q3.pdf"), []byte("%PDF"), 0o644); err != nil {
		t.Fatal(err)
	}
	var form *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			r.ParseMultipartForm(1 << 20)
			form = r
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Write([]byte(r.Header.Get("Content-Type") + " " + string(body)))
	}))
	t.Cleanup(server.Close)
	client := httpclient.New(httpclient.Options{BasePath: dir})

	res, err := client.Form(url.Values{"name": {"Sara Smith"}}).Post(t.Context(), server.URL)
	if err != nil || res.Text() != "application/x-www-form-urlencoded name=Sara+Smith" {
		t.Errorf("form: %q, %v", res.Text(), err)
	}
	res, err = client.BodyFile("q3.pdf", "application/pdf").Put(t.Context(), server.URL)
	if err != nil || res.Text() != "application/pdf %PDF" {
		t.Errorf("body file: %q, %v", res.Text(), err)
	}

	_, err = client.
		Attach("report", httpclient.AttachFile("q3.pdf")).
		Attach("avatar", httpclient.AttachData([]byte("png"), "a.tmp").As("avatar.png")).
		Form(url.Values{"quarter": {"Q3"}}).
		Post(t.Context(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	report, avatar := form.MultipartForm.File["report"][0], form.MultipartForm.File["avatar"][0]
	got := []string{form.FormValue("quarter"), report.Filename, report.Header.Get("Content-Type"), avatar.Filename, avatar.Header.Get("Content-Type")}
	if diff := cmp.Diff([]string{"Q3", "q3.pdf", "application/pdf", "avatar.png", "image/png"}, got); diff != "" {
		t.Errorf("multipart form (-want +got):\n%s", diff)
	}
}

func TestStatusesAreResponsesUnlessEnsuredSuccessful(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"message":"Not found"}`))
	}))
	t.Cleanup(server.Close)
	client := httpclient.New(httpclient.Options{})

	res, err := client.Get(t.Context(), server.URL+"/users?token=secret")
	if err != nil || res.Status != 404 || !res.ClientError() || !res.Failed() || res.Successful() {
		t.Fatalf("got %+v, %v", res, err)
	}

	_, err = client.EnsureSuccessful().Get(t.Context(), server.URL+"/users?token=secret")
	var status *httpclient.StatusError
	if !errors.As(err, &status) || status.Response.Status != 404 {
		t.Fatalf("err = %v, want a status error", err)
	}
	if want := "httpclient: the request to " + server.URL + `/users returned 404 Not Found: {"message":"Not found"}`; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestStatusErrorsSayWhetherSendingAgainCanSucceed(t *testing.T) {
	for status, permanent := range map[int]bool{
		http.StatusBadRequest:          true,
		http.StatusNotFound:            true,
		http.StatusGone:                true,
		http.StatusUnprocessableEntity: true,
		http.StatusRequestTimeout:      false,
		http.StatusConflict:            false,
		http.StatusTooManyRequests:     false,
		http.StatusInternalServerError: false,
		http.StatusServiceUnavailable:  false,
	} {
		err := (&httpclient.Response{Status: status, URL: &url.URL{Scheme: "https", Host: "discord.com"}}).EnsureSuccessful()

		// A queued delivery stops retrying on an error with this method.
		refused, ok := errors.AsType[interface {
			error
			Permanent() bool
		}](err)
		if got := ok && refused.Permanent(); got != permanent {
			t.Errorf("a %d response is permanent = %v, want %v", status, got, permanent)
		}
	}
}

func TestJSONFailuresNameTheBody(t *testing.T) {
	res := &httpclient.Response{Status: 200, Body: []byte("<html>"), URL: &url.URL{Scheme: "https", Host: "example.com", RawQuery: "key=secret"}}
	type user struct{ Login string }

	_, err := res.JSON[user]()

	var decode *httpclient.DecodeError
	if !errors.As(err, &decode) || !strings.HasPrefix(err.Error(), "httpclient: the response from https://example.com (200) can't be decoded as httpclient_test.user (its body starts: <html>)") {
		t.Errorf("err = %v", err)
	}
}

func TestRetriesUntilASuccess(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)
	var statuses []int
	client := httpclient.New(httpclient.Options{}).AfterResponse(func(res *httpclient.Response) {
		statuses = append(statuses, res.Status)
	})

	started := time.Now()
	res, err := client.Retry(3, 20*time.Millisecond, 40*time.Millisecond).Get(t.Context(), server.URL)
	if err != nil || res.Status != 200 {
		t.Fatalf("got %v, %v", res, err)
	}

	if elapsed := time.Since(started); elapsed < 60*time.Millisecond {
		t.Errorf("the retries waited %s, want at least 60ms", elapsed)
	}
	if diff := cmp.Diff([]int{503, 503, 200}, statuses); diff != "" {
		t.Errorf("responses (-want +got):\n%s", diff)
	}
}

func TestRetriesReturnTheLastError(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)
	var seen []int
	client := httpclient.New(httpclient.Options{}).Retry(5).RetryWhen(func(err error, attempt int) bool {
		seen = append(seen, attempt)
		return attempt < 2
	})

	_, err := client.Get(t.Context(), server.URL)

	var status *httpclient.StatusError
	if !errors.As(err, &status) || status.Response.Status != 429 {
		t.Errorf("err = %v, want the last status error", err)
	}
	if attempts.Load() != 2 || !cmp.Equal(seen, []int{1, 2}) {
		t.Errorf("made %d attempts and asked about %v, want 2 and [1 2]", attempts.Load(), seen)
	}
}

func TestRetryAfterSetsTheShortestWait(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		header   string
		client   func(c *httpclient.Client) *httpclient.Client
		attempts int32
		atLeast  time.Duration
	}{
		{"seconds within the timeout", 503, "1", func(c *httpclient.Client) *httpclient.Client { return c.Timeout(5 * time.Second) }, 2, time.Second},
		{"seconds within the total timeout", 429, "1", func(c *httpclient.Client) *httpclient.Client {
			return c.Timeout(200 * time.Millisecond).TotalTimeout(3 * time.Second)
		}, 2, time.Second},
		{"a date that has passed", 503, "Mon, 01 Jan 2001 00:00:00 GMT", func(c *httpclient.Client) *httpclient.Client { return c }, 2, 0},
		{"another status", 500, "3600", func(c *httpclient.Client) *httpclient.Client { return c }, 2, 0},
		{"longer than the timeout", 429, "3600", func(c *httpclient.Client) *httpclient.Client { return c.Timeout(5 * time.Second) }, 1, 0},
		{"longer than the backoff without a timeout", 503, "1", func(c *httpclient.Client) *httpclient.Client { return c.Timeout(0) }, 1, 0},
		{"longer than the total timeout", 503, "1", func(c *httpclient.Client) *httpclient.Client {
			return c.Timeout(5 * time.Second).TotalTimeout(500 * time.Millisecond)
		}, 1, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) == 1 {
					w.Header().Set("Retry-After", test.header)
					w.WriteHeader(test.status)
				}
			}))
			t.Cleanup(server.Close)

			started := time.Now()
			res, err := test.client(httpclient.New(httpclient.Options{}).Retry(2, 10*time.Millisecond)).Get(t.Context(), server.URL)
			elapsed := time.Since(started)

			var status *httpclient.StatusError
			switch {
			case attempts.Load() != test.attempts:
				t.Errorf("made %d attempts, want %d", attempts.Load(), test.attempts)
			case test.attempts == 2 && (err != nil || res.Status != 200):
				t.Errorf("got %v, %v, want the second attempt's 200", res, err)
			case test.attempts == 1 && (!errors.As(err, &status) || status.Response.Status != test.status):
				t.Errorf("err = %v, want the first attempt's %d", err, test.status)
			case elapsed < test.atLeast || test.atLeast == 0 && elapsed > 500*time.Millisecond:
				t.Errorf("took %s, want at least %s and no long wait", elapsed, test.atLeast)
			}
		})
	}
}

func TestTotalTimeoutCutsAnAttempt(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	started := time.Now()
	_, err := httpclient.New(httpclient.Options{}).Timeout(5*time.Second).Retry(3, 10*time.Millisecond).TotalTimeout(200*time.Millisecond).Get(t.Context(), server.URL)
	elapsed := time.Since(started)

	var failed *httpclient.ConnectionError
	if !errors.As(err, &failed) || !failed.Timeout() {
		t.Errorf("err = %v, want a timeout", err)
	}
	if attempts.Load() != 1 || elapsed < 200*time.Millisecond || elapsed > time.Second {
		t.Errorf("made %d attempts in %s, want one cut at 200ms", attempts.Load(), elapsed)
	}
}

func TestTimeoutsAreConnectionErrors(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		server.Close()
	})

	_, err := httpclient.New(httpclient.Options{}).Timeout(50*time.Millisecond).Get(t.Context(), server.URL+"/slow?key=secret")

	var failed *httpclient.ConnectionError
	if !errors.As(err, &failed) || !failed.Timeout() || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if want := "httpclient: the request to " + server.URL + "/slow failed: it timed out"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestAContextEndedWithACauseMatchesBoth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	slow := errors.New("routing: GET /probe took longer than 100ms to answer")

	for name, client := range map[string]*httpclient.Client{
		"waiting for a response": httpclient.New(httpclient.Options{}),
		"waiting to retry":       httpclient.New(httpclient.Options{}).Timeout(50*time.Millisecond).Retry(2, time.Hour),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			time.AfterFunc(100*time.Millisecond, func() { cancel(slow) })

			_, err := client.Get(ctx, server.URL)
			if _, ok := errors.AsType[*httpclient.ConnectionError](err); !ok || !errors.Is(err, context.Canceled) || !errors.Is(err, slow) {
				t.Errorf("err = %v, want a connection error matching context.Canceled and the cause", err)
			}
			if want := "httpclient: the request to " + server.URL + " failed: " + slow.Error(); err.Error() != want {
				t.Errorf("message = %q, want %q", err, want)
			}
		})
	}
}

func TestUnreachableHostsAreConnectionErrors(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()

	_, err := httpclient.New(httpclient.Options{}).Get(t.Context(), server.URL)

	var failed *httpclient.ConnectionError
	if !errors.As(err, &failed) || failed.Timeout() {
		t.Errorf("err = %v, want a connection error", err)
	}
}

func TestConnectTimeoutsReuseConnections(t *testing.T) {
	var accepted atomic.Int32
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			accepted.Add(1)
		}
	}
	server.Start()
	t.Cleanup(server.Close)
	client := httpclient.New(httpclient.Options{})

	before := runtime.NumGoroutine()
	for range 20 {
		if _, err := client.ConnectTimeout(5*time.Second).Get(t.Context(), server.URL); err != nil {
			t.Fatal(err)
		}
	}

	if accepted.Load() != 1 {
		t.Errorf("opened %d connections, want 1", accepted.Load())
	}
	if after := runtime.NumGoroutine(); after > before+5 {
		t.Errorf("goroutines grew from %d to %d", before, after)
	}
}

func TestConnectTimeoutsLimitDialing(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)

	_, err := httpclient.New(httpclient.Options{}).ConnectTimeout(time.Nanosecond).Get(t.Context(), server.URL)

	var failed *httpclient.ConnectionError
	if !errors.As(err, &failed) || !failed.Timeout() {
		t.Errorf("err = %v, want a timeout", err)
	}
}

func TestStreamsTimeOutOnlyWhileWaiting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 4 {
			io.WriteString(w, "data: "+string(rune('a'+i))+"\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(30 * time.Millisecond)
		}
		// Then it stalls.
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	res, err := httpclient.New(httpclient.Options{}).Timeout(80*time.Millisecond).Stream(t.Context(), http.MethodGet, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	var data []string
	var streamErr error
	for event, err := range httpclient.Events(res.Body) {
		if err != nil {
			streamErr = err
			break
		}
		data = append(data, event.Data)
	}

	if diff := cmp.Diff([]string{"a", "b", "c", "d"}, data); diff != "" {
		t.Errorf("events (-want +got):\n%s", diff)
	}
	var failed *httpclient.ConnectionError
	if !errors.As(streamErr, &failed) || !failed.Timeout() {
		t.Errorf("err = %v, want a timeout once the stream stalls", streamErr)
	}
}

func TestFailedStreamsKeepTheStartOfTheirBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(strings.Repeat("x", 20<<10)))
	}))
	t.Cleanup(server.Close)

	_, err := httpclient.New(httpclient.Options{}).EnsureSuccessful().Stream(t.Context(), http.MethodGet, server.URL)

	var status *httpclient.StatusError
	if !errors.As(err, &status) || len(status.Response.Body) != 8<<10 {
		t.Errorf("err = %v, want a status error with 8 KiB of the body", err)
	}
}

func TestHooksSeeEachRequestAndResponse(t *testing.T) {
	server := echo(t)
	client := httpclient.New(httpclient.Options{}).BeforeSending(func(req *http.Request) error {
		if req.URL.Host == strings.TrimPrefix(server.URL, "http://") {
			req.Header.Set("X-Tenant", "acme")
		}
		return nil
	})

	res, err := client.Get(t.Context(), server.URL)
	if err != nil || !strings.HasSuffix(res.Header.Get("X-Seen"), "| acme") {
		t.Errorf("got %q, %v", res.Header.Get("X-Seen"), err)
	}

	refused := errors.New("refused")
	_, err = client.Retry(3).BeforeSending(func(*http.Request) error { return refused }).Get(t.Context(), server.URL)
	if !errors.Is(err, refused) {
		t.Errorf("err = %v, want the hook's error", err)
	}
}

func TestRedirectPolicy(t *testing.T) {
	server := httptest.NewServer(http.RedirectHandler("/elsewhere", http.StatusFound))
	t.Cleanup(server.Close)

	res, err := httpclient.New(httpclient.Options{}).CheckRedirect(func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}).Get(t.Context(), server.URL)

	if err != nil || res.Status != 302 || !res.Redirect() {
		t.Errorf("got %v, %v, want the redirect itself", res, err)
	}
}

func TestEventsFollowTheSpecification(t *testing.T) {
	body := "\uFEFFevent: added\r\n: a comment\r\nid: 7\r\ndata: first\r\ndata:second\r\n\r\ndata\n\nevent: ignored\n\ndata: unfinished"

	var events []httpclient.Event
	for event, err := range httpclient.Events(strings.NewReader(body)) {
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}

	want := []httpclient.Event{{Name: "added", Data: "first\nsecond", ID: "7"}, {Data: "", ID: "7"}}
	if diff := cmp.Diff(want, events); diff != "" {
		t.Errorf("events (-want +got):\n%s", diff)
	}
}

func TestEventJSONDecodesEventData(t *testing.T) {
	stream := strings.NewReader("data: {\"delta\":\"hi\"}\n\n")
	type chunk struct {
		Delta string `json:"delta"`
	}
	for ev, err := range httpclient.Events(stream) {
		if err != nil {
			t.Fatal(err)
		}
		got, err := ev.JSON[chunk]()
		if err != nil || got.Delta != "hi" {
			t.Fatalf("ev.JSON = (%+v, %v), want {Delta:hi}", got, err)
		}
	}
}

func TestQueryParamAndTypedJSONVerbs(t *testing.T) {
	type payload struct {
		Method string `json:"method"`
		Page   string `json:"page"`
		Filter string `json:"filter"`
		Name   string `json:"name"`
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/not-found" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"missing"}`))
			return
		}
		if r.URL.Path == "/bad-json" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`not json`))
			return
		}
		var in struct {
			Name string `json:"name"`
		}
		if r.Body != nil {
			_ = json.UnmarshalRead(r.Body, &in)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, payload{
			Method: r.Method,
			Page:   r.URL.Query().Get("page"),
			Filter: r.URL.Query().Get("filter"),
			Name:   in.Name,
		})
	}))
	t.Cleanup(server.Close)

	base := httpclient.New(httpclient.Options{}).BaseURL(server.URL).QueryParam("page", "2")
	got, err := base.QueryParam("filter", "active").GetJSON[payload](t.Context(), "/items")
	if err != nil {
		t.Fatalf("GetJSON failed: %v", err)
	}
	if want := (payload{Method: http.MethodGet, Page: "2", Filter: "active"}); got != want {
		t.Errorf("GetJSON = %+v, want %+v", got, want)
	}
	// Ensure QueryParam did not mutate base.
	gotBase, err := base.GetJSON[payload](t.Context(), "/items")
	if err != nil || gotBase.Filter != "" || gotBase.Page != "2" {
		t.Errorf("base after QueryParam = (%+v, %v), want Page=2 Filter=\"\"", gotBase, err)
	}

	body := map[string]string{"name": "Taylor"}
	for _, tc := range []struct {
		method string
		call   func() (payload, error)
	}{
		{http.MethodPost, func() (payload, error) { return base.JSON(body).PostJSON[payload](t.Context(), "/items") }},
		{http.MethodPut, func() (payload, error) { return base.JSON(body).PutJSON[payload](t.Context(), "/items") }},
		{http.MethodPatch, func() (payload, error) { return base.JSON(body).PatchJSON[payload](t.Context(), "/items") }},
		{http.MethodDelete, func() (payload, error) { return base.JSON(body).DeleteJSON[payload](t.Context(), "/items") }},
	} {
		got, err := tc.call()
		if err != nil {
			t.Fatalf("%sJSON failed: %v", tc.method, err)
		}
		if want := (payload{Method: tc.method, Page: "2", Name: "Taylor"}); got != want {
			t.Errorf("%sJSON = %+v, want %+v", tc.method, got, want)
		}
	}

	if _, err := base.GetJSON[payload](t.Context(), "/not-found"); err == nil {
		t.Fatal("GetJSON on 404 returned nil error, want *StatusError")
	} else if status, ok := errors.AsType[*httpclient.StatusError](err); !ok || status.Response.Status != http.StatusNotFound {
		t.Errorf("GetJSON on 404 returned %v, want *StatusError with status 404", err)
	}

	if _, err := base.GetJSON[payload](t.Context(), "/bad-json"); err == nil {
		t.Fatal("GetJSON on invalid JSON returned nil error, want *DecodeError")
	} else if _, ok := errors.AsType[*httpclient.DecodeError](err); !ok {
		t.Errorf("GetJSON on invalid JSON returned %v, want *DecodeError", err)
	}
}
