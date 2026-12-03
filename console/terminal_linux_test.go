package console_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"go.laravel.com/internal/terminal"

	"go.laravel.com/console"
)

// screen is a pseudo-terminal: the console reads keys from it and draws on
// it, and the test types and reads what was drawn.
type screen struct {
	keys *os.File
	tty  *os.File

	mu    sync.Mutex
	drawn bytes.Buffer
}

func openScreen(t *testing.T) *screen {
	t.Helper()
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "1")

	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip("no pseudo-terminals here:", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	tty, err := os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := &screen{keys: master, tty: tty}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			s.mu.Lock()
			s.drawn.Write(buf[:n])
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	// Closing the master ends the console's read of tty, which outlives the
	// test. The tty itself stays open for the rest of the run, so that read
	// can't land on a later test's terminal through a reused descriptor
	// number.
	t.Cleanup(func() { master.Close() })

	return s
}

// typeKeys sends each key in turn, as someone pressing them would. It runs
// beside the prompt, so a failed write shows as the prompt's wrong answer.
func (s *screen) typeKeys(keys ...string) {
	for _, key := range keys {
		time.Sleep(20 * time.Millisecond)
		if _, err := s.keys.WriteString(key); err != nil {
			return
		}
	}
}

func (s *screen) output() string {
	time.Sleep(50 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.drawn.String()
}

func TestSuggestionsCompleteTheAnswerOnATerminal(t *testing.T) {
	for _, tt := range []struct {
		name string
		keys []string
		want string
	}{
		{"Tab takes the first match", []string{"r", "\t", "\r"}, "Rust"},
		{"the arrow keys pick another", []string{"\x1b[B", "\x1b[B", "\r"}, "Rust"},
		{"what's typed wins over no pick", []string{"Zig", "\r"}, "Zig"},
		{"keys that arrive in one read", []string{"r\t\r"}, "Rust"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openScreen(t)
			c := console.New(s.tty, s.tty, s.tty)
			go s.typeKeys(tt.keys...)

			// A lost Enter leaves the prompt waiting, so a deadline turns it into a failure.
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			answer, err := c.Ask(ctx, "Which language?", console.Suggest("Go", "Rust", "TypeScript"))
			if err != nil || answer != tt.want {
				t.Errorf("Ask returned %q, %v; want %q", answer, err, tt.want)
			}
			if out := s.output(); !strings.Contains(out, "› Which language?\r\n  "+tt.want+"\r\n") {
				t.Errorf("the terminal shows %q, want the question and its answer", out)
			}
		})
	}
}

func TestMultilineAnswersOnATerminal(t *testing.T) {
	s := openScreen(t)
	c := console.New(s.tty, s.tty, s.tty)
	go s.typeKeys("A blog", "\r", "for cats", "\x1b", "\r")

	answer, err := c.Ask(t.Context(), "Describe your project", console.Multiline(), console.Required())
	if err != nil || answer != "A blog\nfor cats" {
		t.Errorf("Ask returned %q, %v", answer, err)
	}
	if out := s.output(); !strings.Contains(out, "› Describe your project\r\n  A blog\r\n  for cats\r\n") {
		t.Errorf("the terminal shows %q, want the question and both lines of the answer", out)
	}
}

func TestATableLinesUpCellsByTheTextTheyShow(t *testing.T) {
	s := openScreen(t)
	t.Setenv("NO_COLOR", "")
	c := console.New(nil, s.tty, s.tty)

	c.Table([]string{"Status", "Run"}, [][]string{
		{c.Paint(console.Success, "Completed"), "1"},
		{c.Paint(console.Error, "Failed"), "2"},
	})

	want := "┌───────────┬─────┐\r\n" +
		"│ Status    ┆ Run │\r\n" +
		"╞═══════════╪═════╡\r\n" +
		"│ \x1b[38;5;42mCompleted\x1b[0m ┆ 1   │\r\n" +
		"│ \x1b[38;5;204mFailed\x1b[0m    ┆ 2   │\r\n" +
		"└───────────┴─────┘\r\n"
	if out := s.output(); out != want {
		t.Errorf("the terminal shows %q, want %q", out, want)
	}
}

func TestProgressDrawsABarAndEndsWithItsMessage(t *testing.T) {
	s := openScreen(t)
	c := console.New(nil, s.tty, s.tty)

	bar := c.Progress(4, "Deleting drafts...")
	bar.Advance(2)
	c.Warn("Skipped a locked draft.")
	bar.Advance(2)
	bar.Finish("Drafts deleted.")

	out := s.output()
	for _, want := range []string{
		"Deleting drafts...  " + strings.Repeat("━", 24) + "  0/4",
		"\r\x1b[2K▲ Skipped a locked draft.\r\n",
		"  4/4",
		"\r\x1b[2K◆ Drafts deleted.\r\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the terminal shows %q, want it to contain %q", out, want)
		}
	}
	if !strings.HasSuffix(out, "◆ Drafts deleted.\r\n") {
		t.Errorf("the terminal ends with %q, want the bar replaced by its message", out)
	}
}

func TestAProgressHintShowsUnderTheBar(t *testing.T) {
	s := openScreen(t)
	c := console.New(nil, s.tty, s.tty)

	bar := c.Progress(2, "Importing users...")
	bar.Hint("users.csv")
	bar.Advance(1)
	bar.Hint("")
	bar.Advance(1)
	bar.Finish("Imported.")

	out := s.output()
	if want := "  0/2\r\n  users.csv"; !strings.Contains(out, want) {
		t.Errorf("the terminal shows %q, want the hint under the bar, %q", out, want)
	}
	last := out[strings.LastIndex(out, "2/2"):]
	if strings.Contains(last, "users.csv") || !strings.HasSuffix(out, "◆ Imported.\r\n") {
		t.Errorf("after the hint was removed, the terminal shows %q", last)
	}
}

func TestSpinFailsWithItsMessageOnATerminal(t *testing.T) {
	s := openScreen(t)
	c := console.New(nil, s.tty, s.tty)

	_, err := c.Spin("Loading users...", func() (int, error) {
		time.Sleep(200 * time.Millisecond)

		return 0, errors.New("the database is down")
	})
	if err == nil {
		t.Fatal("Spin returned no error")
	}
	out := s.output()
	if !strings.Contains(out, "◐ Loading users...") || !strings.HasSuffix(out, "\r\x1b[2K■ Loading users...\r\n") {
		t.Errorf("the terminal shows %q, want the spinner turning, then the failure", out)
	}
}

func TestMenusOnATerminal(t *testing.T) {
	roles := []string{"admin", "editor", "viewer", "billing"}
	for _, tt := range []struct {
		name    string
		keys    []string
		ask     func(ctx context.Context, c *console.Console) (string, error)
		want    string
		showing string
	}{
		{"a choice with the arrow keys", []string{"\x1b[B", "\x1b[B", "\r"}, func(ctx context.Context, c *console.Console) (string, error) {
			return c.Choice(ctx, "Which role?", roles, console.Hint("Pick one."))
		}, "viewer", "  Pick one.\r\n"},
		{"a search that filters the choices", []string{"bil", "\r"}, func(ctx context.Context, c *console.Console) (string, error) {
			return c.Choice(ctx, "Which role?", roles, console.Searchable(), console.Placeholder("Type to search"))
		}, "billing", "› Which role? Type to search"},
		{"a choice that Validate rejects", []string{"\r", "\x1b[B", "\r"}, func(ctx context.Context, c *console.Console) (string, error) {
			return c.Choice(ctx, "Which role?", roles, console.Validate(func(role string) error {
				if role == "admin" {
					return errors.New("Pick a role without full access.")
				}

				return nil
			}))
		}, "editor", "Pick a role without full access."},
		{"several choices with the space bar", []string{" ", "\x1b[B", "\x1b[B", " ", "\r"}, func(ctx context.Context, c *console.Console) (string, error) {
			picked, err := c.MultiChoice(ctx, "Which roles?", roles, console.Defaults("editor"))
			return strings.Join(picked, ", "), err
		}, "admin, editor, viewer", "◼ editor"},
		{"a required choice", []string{"\r", " ", "\r"}, func(ctx context.Context, c *console.Console) (string, error) {
			picked, err := c.MultiChoice(ctx, "Which roles?", roles, console.Required())
			return strings.Join(picked, ", "), err
		}, "admin", "Choose at least one option."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openScreen(t)
			c := console.New(s.tty, s.tty, s.tty)
			go s.typeKeys(tt.keys...)

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			answer, err := tt.ask(ctx, c)
			if err != nil || answer != tt.want {
				t.Errorf("the menu returned %q, %v; want %q", answer, err, tt.want)
			}
			out := s.output()
			if !strings.Contains(out, tt.showing) || !strings.HasSuffix(out, "\r\n  "+tt.want+"\r\n") {
				t.Errorf("the terminal shows %q, want %q and then the answer", out, tt.showing)
			}
		})
	}
}

func TestSelectShowsLabelsAndHintsOnATerminal(t *testing.T) {
	s := openScreen(t)
	c := console.New(s.tty, s.tty, s.tty)
	go s.typeKeys("\x1b[B", "\r")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	type plan struct{ seats int }
	answer, err := c.Select(ctx, "Which plan?", []console.Item[plan]{
		{Value: plan{1}, Label: "Solo", Hint: "One seat"},
		{Value: plan{10}, Label: "Team", Hint: "Ten seats"},
	})
	if err != nil || answer.seats != 10 {
		t.Errorf("Select returned %v, %v; want the Team plan's value", answer, err)
	}
	out := s.output()
	if !strings.Contains(out, "○ Solo  One seat") || !strings.HasSuffix(out, "› Which plan?\r\n  Team\r\n") {
		t.Errorf("the terminal shows %q, want each label with its hint, then the label picked", out)
	}
}

func TestAPlaceholderShowsInTheEmptyAnswer(t *testing.T) {
	s := openScreen(t)
	c := console.New(s.tty, s.tty, s.tty)
	go s.typeKeys("taylor@laravel.com", "\r")

	answer, err := c.Ask(t.Context(), "Email?", console.Placeholder("you@example.com"), console.Hint("We never share it."))
	if err != nil || answer != "taylor@laravel.com" {
		t.Errorf("Ask returned %q, %v", answer, err)
	}
	out := s.output()
	if !strings.Contains(out, "› Email? you@example.com\r\n  We never share it.") || !strings.HasSuffix(out, "› Email?\r\n  taylor@laravel.com\r\n") {
		t.Errorf("the terminal shows %q", out)
	}
}

func TestPromptColorsAndSpacingMatchTheTheme(t *testing.T) {
	s := openScreen(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	c := console.New(s.tty, s.tty, s.tty)
	go s.typeKeys("\r", "\x1b[B", "\r")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := c.Choice(ctx, "Which role?", []string{"admin", "editor"}, console.Validate(func(role string) error {
		if role == "admin" {
			return errors.New("Pick another role.")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	c.Success("Role saved.")

	out := s.output()
	accent := terminal.Accent.Paint("›", terminal.RGB)
	warning := terminal.Warning.Paint("›", terminal.RGB)
	warnMark := terminal.Warning.Paint("▲", terminal.RGB)
	muted := terminal.Muted.Paint("›", terminal.RGB)
	mutedAnswer := terminal.Muted.Paint("editor", terminal.RGB)
	for _, want := range []string{
		accent + " Which role?",
		warning + " Which role?\r\n  " + warnMark + " Pick another role.",
		muted + " Which role?\r\n  " + mutedAnswer + "\r\n\r\n" + terminal.Success.Paint("◆", terminal.RGB) + " Role saved.\r\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the terminal shows %q, want %q", out, want)
		}
	}
}

func TestCancelledPromptUsesErrorMarker(t *testing.T) {
	s := openScreen(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	c := console.New(s.tty, s.tty, s.tty)
	go s.typeKeys("\x03")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := c.Choice(ctx, "Which role?", []string{"admin", "editor"})
	if err == nil {
		t.Fatal("expected cancellation error")
	}

	want := terminal.Error.Paint("›", terminal.RGB) + " Which role?\r\n"
	if out := s.output(); !strings.HasSuffix(out, want) {
		t.Errorf("the terminal shows %q, want suffix %q", out, want)
	}
}

func TestConfirmOnATerminal(t *testing.T) {
	s := openScreen(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	c := console.New(s.tty, s.tty, s.tty)
	go s.typeKeys("\x1b[C", "\r")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	confirmed, err := c.Confirm(ctx, "Continue?", true)
	if err != nil {
		t.Fatal(err)
	}
	if confirmed {
		t.Fatal("confirmed = true after toggling from Yes to No")
	}

	out := s.output()
	wantAnswered := terminal.Muted.Paint("›", terminal.RGB) + " Continue?\r\n  " + terminal.Muted.Paint("No", terminal.RGB) + "\r\n"
	if !strings.HasSuffix(out, wantAnswered) {
		t.Errorf("the terminal shows %q, want suffix %q", out, wantAnswered)
	}
}

func TestAProgressGroupDrawsItsBarsTogether(t *testing.T) {
	s := openScreen(t)
	c := console.New(nil, s.tty, s.tty)

	group := c.ProgressGroup("Preparing...")
	assets := group.Spinner("Building assets...")
	records := group.Progress(2, "Importing records...")
	records.Advance(2)
	records.Finish("Records imported.")
	assets.Fail("The build failed.")
	group.Finish("Ready.")

	out := s.output()
	for _, want := range []string{
		" Preparing...\r\n  ◓ Building assets...\r\n  ◓ Importing records...",
		"Importing records...  " + strings.Repeat("━", 24) + "  2/2",
		"◆ Records imported.",
		"■ The build failed.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the terminal shows %q, want it to contain %q", out, want)
		}
	}
	if !strings.HasSuffix(out, "■ Ready.\r\n") {
		t.Errorf("the terminal ends with %q, want the group to end failed", out)
	}
}

func TestTheLogWritesAboveAProgressBar(t *testing.T) {
	s := openScreen(t)
	stderr := os.Stderr
	os.Stderr = s.tty
	t.Cleanup(func() { os.Stderr = stderr })
	c := console.New(nil, os.Stdout, os.Stderr)
	logger := slog.New(slog.NewTextHandler(terminal.Stderr, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))

	bar := c.Progress(2, "Deploying...")
	logger.Info("Step finished.")
	bar.Advance(1)
	bar.Finish("Deployed.")

	// The bar is cleared before the line, and drawn again after it.
	drawn := s.output()
	want := "0/2\r\x1b[2Klevel=INFO msg=\"Step finished.\"\r\n\r\x1b[2K◐ Deploying...  "
	if !strings.Contains(drawn, want) {
		t.Errorf("the screen shows %q", drawn)
	}
}

func waitTermios(t *testing.T, tty *os.File, match func(*unix.Termios) bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		termios, err := unix.IoctlGetTermios(int(tty.Fd()), unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if match(termios) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for terminal mode change")
}

func TestSecretRestoresTerminalEchoOnTrappedSignal(t *testing.T) {
	s := openScreen(t)
	c := console.New(s.tty, s.tty, s.tty)
	signals := make(chan os.Signal, 1)
	c.Signals = signals

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Secret(ctx, "Password")
		done <- err
	}()

	waitTermios(t, s.tty, func(mode *unix.Termios) bool { return mode.Lflag&unix.ECHO == 0 })
	signals <- os.Interrupt

	err := <-done
	if exit, ok := errors.AsType[*console.ExitError](err); !ok || exit.Code != 130 {
		t.Fatalf("Secret returned %v, want exit status 130", err)
	}
	mode, err := unix.IoctlGetTermios(int(s.tty.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	if mode.Lflag&unix.ECHO == 0 {
		t.Error("Secret left terminal echo disabled after a trapped signal")
	}
}

func TestRawPromptsStopAndRestoreTerminalOnTrappedSignal(t *testing.T) {
	for _, tt := range []struct {
		name string
		ask  func(ctx context.Context, c *console.Console) error
	}{
		{"menu", func(ctx context.Context, c *console.Console) error {
			_, err := c.Choice(ctx, "Which role?", []string{"admin", "editor"})
			return err
		}},
		{"editor", func(ctx context.Context, c *console.Console) error {
			_, err := c.Ask(ctx, "Email?", console.Hint("Work address."))
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openScreen(t)
			c := console.New(s.tty, s.tty, s.tty)
			signals := make(chan os.Signal, 2)
			c.Signals = signals

			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- tt.ask(ctx, c) }()

			waitTermios(t, s.tty, func(mode *unix.Termios) bool { return mode.Lflag&unix.ICANON == 0 })
			signals <- syscall.SIGHUP
			signals <- syscall.SIGTERM

			err := <-done
			if exit, ok := errors.AsType[*console.ExitError](err); !ok || exit.Code != 130 {
				t.Fatalf("%s returned %v, want exit status 130", tt.name, err)
			}
			mode, err := unix.IoctlGetTermios(int(s.tty.Fd()), unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			if mode.Lflag&unix.ICANON == 0 || mode.Lflag&unix.ECHO == 0 {
				t.Errorf("%s left terminal in raw mode (Lflag=%#x)", tt.name, mode.Lflag)
			}
		})
	}
}

func TestAPromptThatStopsEarlyLeavesTheNextKeysForTheNextPromptOnATerminal(t *testing.T) {
	for _, tt := range []struct {
		name string
		ask  func(ctx context.Context, c *console.Console) error
	}{
		{"menu", func(ctx context.Context, c *console.Console) error {
			_, err := c.Choice(ctx, "Which role?", []string{"admin", "editor"})
			return err
		}},
		{"editor", func(ctx context.Context, c *console.Console) error {
			_, err := c.Ask(ctx, "Email?")
			return err
		}},
		{"secret", func(ctx context.Context, c *console.Console) error {
			_, err := c.Secret(ctx, "Password")
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openScreen(t)
			c := console.New(s.tty, s.tty, s.tty)
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			if err := tt.ask(ctx, c); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the first prompt returned %v, want the context's error", err)
			}

			go s.typeKeys("\x1b[B", "\r")
			ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if role, err := c.Choice(ctx, "Which role?", []string{"admin", "editor"}); err != nil || role != "editor" {
				t.Errorf("the next menu returned %q, %v", role, err)
			}
		})
	}
}

func TestSecretHidesTheAnswerAndLeavesTheNextLineOnATerminal(t *testing.T) {
	s := openScreen(t)
	c := console.New(s.tty, s.tty, s.tty)
	go s.typeKeys("hunter3", "\x7f2\rtaylor@laravel.com\r")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	password, err := c.Secret(ctx, "Password")
	if err != nil || password != "hunter2" {
		t.Errorf("Secret returned %q, %v", password, err)
	}
	if email, err := c.Ask(ctx, "Email?"); err != nil || email != "taylor@laravel.com" {
		t.Errorf("the next Ask returned %q, %v", email, err)
	}
	if out := s.output(); strings.Contains(out, "hunter") {
		t.Errorf("the terminal shows the secret: %q", out)
	}
}
