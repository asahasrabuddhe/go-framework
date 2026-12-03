package laravel

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/console"
)

func TestServeRefusesAKeyThatIsntValid(t *testing.T) {
	app := application(t, t.TempDir(), func(cfg *config.Config) { cfg.App.Key = "base64:dG9vIHNob3J0" })

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	err := app.serve(ctx, "127.0.0.1:0", console.New(nil, &out, &out))

	if err == nil || !strings.Contains(err.Error(), "is 9 bytes, but AES-256-CBC needs 32") {
		t.Errorf("serve returned %v, want the key's problem", err)
	}
	if strings.Contains(out.String(), "Server running") {
		t.Errorf("serve started with a key that isn't valid:\n%s", out.String())
	}
}

func TestServeStopsItsTicksWhenTheServerFails(t *testing.T) {
	app := application(t, t.TempDir(), func(cfg *config.Config) { cfg.Server.ShutdownTimeout = time.Second })
	var runs atomic.Int64
	app.ticks = []Tick{{Name: "count", Every: 5 * time.Millisecond, Immediately: true, Run: func(context.Context) error {
		runs.Add(1)
		return nil
	}}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener.Close()

	var out bytes.Buffer
	if err := app.serveOn(t.Context(), listener, console.New(nil, &out, &out)); !errors.Is(err, net.ErrClosed) {
		t.Errorf("serveOn returned %v, want the listener's error", err)
	}

	ran := runs.Load()
	time.Sleep(50 * time.Millisecond)
	if more := runs.Load() - ran; more > 0 {
		t.Errorf("the tick ran %d more times after serveOn returned", more)
	}
}

func TestServeHoldsConnectionsPastMaxConnections(t *testing.T) {
	app := application(t, t.TempDir(), func(cfg *config.Config) {
		cfg.Server.MaxConnections = 1
		cfg.Server.ShutdownTimeout = time.Second
	})
	ctx, cancel := context.WithCancel(t.Context())
	output, written := io.Pipe()
	served := make(chan error, 1)
	go func() { served <- app.serve(ctx, "127.0.0.1:0", console.New(nil, written, written)) }()
	defer func() {
		cancel()
		if err := <-served; err != nil {
			t.Errorf("serve returned %v", err)
		}
	}()

	banner, err := bufio.NewReader(output).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, output)
	_, rest, _ := strings.Cut(banner, "http://")
	addr, _, _ := strings.Cut(rest, "`")

	get := func(conn net.Conn, wait time.Duration) (string, error) {
		if _, err := io.WriteString(conn, "GET /up HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			return "", err
		}
		conn.SetReadDeadline(time.Now().Add(wait))

		return bufio.NewReader(conn).ReadString('\n')
	}
	first, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := get(first, 5*time.Second); !strings.HasPrefix(status, "HTTP/1.1 200") {
		t.Fatalf("the first connection got %q, %v", status, err)
	}
	second, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	if status, err := get(second, 100*time.Millisecond); err == nil {
		t.Errorf("a second connection was answered with %q while the first was open", status)
	}
	first.Close()
	second.SetReadDeadline(time.Now().Add(5 * time.Second))
	if status, err := bufio.NewReader(second).ReadString('\n'); !strings.HasPrefix(status, "HTTP/1.1 200") {
		t.Errorf("once the first connection closed, the second got %q, %v", status, err)
	}
}
