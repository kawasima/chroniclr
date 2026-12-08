package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/plain"
)

const (
	// callTimeout bounds one call of an adapter's program.
	callTimeout = 60 * time.Second
	// outputLimit bounds what one call may print on stdout.
	outputLimit = 8 << 20
	// stderrLimit bounds what of stderr is kept for an error.
	stderrLimit = 4096
)

// waitDelay bounds how long a call waits for the output of a program
// that was killed or has exited: a process it left behind may hold its
// output open.
var waitDelay = 2 * time.Second

// ExitError is a program that ran and exited with a status other than 0.
// Stdout holds what it printed, which some programs, such as gh, print
// even then.
type ExitError struct {
	Code   int
	Stdout []byte
	msg    string
}

func (e *ExitError) Error() string { return e.msg }

// Exec runs the program at path with args and stdin, without a shell, and
// returns what it printed on stdout. Every program Chroniclr runs to reach
// a source runs through it, so each is bounded alike: in time, in what it
// prints, and in how long a process it leaves behind is waited for. What
// it printed on stderr is kept up to a bound and shaped by plain before it
// reaches any message. A program not found is ErrUnavailable.
func Exec(ctx context.Context, path string, args []string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = waitDelay
	cmd.Stdin = bytes.NewReader(stdin)
	stdout := &limited{max: outputLimit}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &limitedWriter{w: &stderr, n: stderrLimit}
	err := cmd.Run()
	name := plain.Line(path)
	why := plain.OneLine(strings.TrimSpace(stderr.String()))
	var exit *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("%w: %s is not installed", ErrUnavailable, name)
	case stdout.over:
		return nil, fmt.Errorf("%s printed more than %d bytes", name, outputLimit)
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%s did not answer in %s", name, callTimeout)
	case errors.As(err, &exit):
		return nil, &ExitError{Code: exit.ExitCode(), Stdout: stdout.buf.Bytes(), msg: fmt.Sprintf("%s exited with status %d: %s", name, exit.ExitCode(), why)}
	case err != nil:
		return nil, fmt.Errorf("%s could not be run: %v", name, err)
	}
	return stdout.buf.Bytes(), nil
}

// Pager guards a listing that goes on page by page from cursors a service
// gives: a page that says more follows must give a cursor that is not
// empty and was not given before in the same listing, so that a service
// repeating a page, or going round a cycle of them, ends the listing as
// failed instead of keeping it going.
type Pager struct{ seen map[string]bool }

// More reports whether to ask for the page at cursor, after a page that
// said more follows (more) or not. It fails when the cursor cannot move
// the listing on.
func (p *Pager) More(more bool, cursor string) (bool, error) {
	if !more {
		return false, nil
	}
	if cursor == "" {
		return false, errors.New("the service said more follows but gave no cursor")
	}
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	if p.seen[cursor] {
		return false, fmt.Errorf("the service gave the cursor %q a second time", plain.Line(cursor))
	}
	p.seen[cursor] = true
	return true, nil
}
