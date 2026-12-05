package process

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// outputLimit is how much of each output an error's message holds, from
// its end.
const outputLimit = 2000

// Result holds the exit status and captured output of a completed process.
type Result struct {
	// Command is the formatted command line returned by [Command.String].
	Command string
	// ExitCode is the process exit code, or -1 if the process was killed by a
	// signal or timed out.
	ExitCode int
	// Output contains captured standard output. It is empty when [Runner.Quietly]
	// is enabled.
	Output string
	// ErrorOutput contains captured standard error. It is empty when
	// [Runner.Quietly] is enabled.
	ErrorOutput string
}

// Successful reports whether the process exited with status code 0.
func (r *Result) Successful() bool {
	return r.ExitCode == 0
}

// Failed reports whether the process exited with a non-zero status code or was
// killed by a signal.
func (r *Result) Failed() bool {
	return !r.Successful()
}

// EnsureSuccessful returns an [*ExitError] if the process failed, or nil if it
// exited with status code 0.
func (r *Result) EnsureSuccessful() error {
	if r.Failed() {
		return &ExitError{Result: r}
	}

	return nil
}

// ExitError is returned by [Result.EnsureSuccessful] or a runner configured
// with [Runner.EnsureSuccessful] when a process fails or is terminated by a
// signal. Its message includes the command, exit status, and the tail of its
// output.
type ExitError struct {
	Result *Result
}

// Error formats the exit failure along with the tail of the process output.
func (e *ExitError) Error() string {
	if e.Result.ExitCode < 0 {
		return fmt.Sprintf("process: `%s` was killed by a signal", e.Result.Command) + describe(e.Result)
	}

	return fmt.Sprintf("process: `%s` failed with exit code %d", e.Result.Command, e.Result.ExitCode) + describe(e.Result)
}

// TraceSummary describes the exit by its status, without the process's
// output.
func (e *ExitError) TraceSummary() (string, string) {
	if e.Result.ExitCode < 0 {
		return "signal", "the process exited with a signal"
	}

	return strconv.Itoa(e.Result.ExitCode), fmt.Sprintf("exited with code %d", e.Result.ExitCode)
}

// TimeoutError is returned when a process exceeds its [Runner.Timeout] or
// [Runner.IdleTimeout] and is killed. Its message includes the command,
// duration limit, and the tail of its output.
type TimeoutError struct {
	// Result holds any output captured before the process was killed. Its
	// ExitCode is -1.
	Result *Result
	// Timeout is the duration limit that elapsed.
	Timeout time.Duration
	// Idle reports whether the process exceeded [Runner.IdleTimeout] rather
	// than [Runner.Timeout].
	Idle bool
}

// Error formats the timeout failure along with the tail of the process output.
func (e *TimeoutError) Error() string {
	if e.Idle {
		return fmt.Sprintf("process: `%s` wrote no output for %s and was killed", e.Result.Command, e.Timeout) + describe(e.Result)
	}

	return fmt.Sprintf("process: `%s` ran past its timeout of %s and was killed", e.Result.Command, e.Timeout) + describe(e.Result)
}

// TraceSummary describes the timeout without the process's output.
func (e *TimeoutError) TraceSummary() (string, string) {
	return "timeout", "the process timed out"
}

// StartError is returned when a process cannot be started, such as when the
// executable is missing. It wraps the underlying [os/exec] error, so
// errors.Is(err, exec.ErrNotFound) detects a missing binary.
type StartError struct {
	// Command is the formatted command line returned by [Command.String].
	Command string
	// Dir is the working directory in which the process attempted to start.
	Dir string
	// Err is the underlying error from starting the process.
	Err error
}

// Error formats the startup failure with the command, working directory, and
// underlying error.
func (e *StartError) Error() string {
	return fmt.Sprintf("process: can't start `%s` in %s: %v", e.Command, e.Dir, e.Err)
}

// Unwrap returns the underlying error that prevented the process from starting.
func (e *StartError) Unwrap() error {
	return e.Err
}

// describe returns the end of a result's output and error output, for an
// error's message.
func describe(result *Result) string {
	var b strings.Builder
	for _, output := range []struct{ title, text string }{{"Output", result.Output}, {"Error output", result.ErrorOutput}} {
		text := strings.TrimRight(output.text, " \t\r\n")
		if text == "" {
			continue
		}
		if len(text) > outputLimit {
			start := len(text) - outputLimit
			for start < len(text) && !utf8.RuneStart(text[start]) {
				start++
			}
			text = "…" + text[start:]
		}
		fmt.Fprintf(&b, "\n\n%s:\n%s", output.title, text)
	}

	return b.String()
}
