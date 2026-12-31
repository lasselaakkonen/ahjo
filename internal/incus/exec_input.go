package incus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
)

// ExecInputContext runs argv in container as uid with stdin as its input and
// returns its stdout. It exists for passing secrets in: stdin, unlike argv and
// --env, is not visible in process listings.
//
// Neither argv nor the command's stderr appears in the error or on the user's
// terminal, so a tool that echoes its input on failure can't leak it. Scripts
// signal their failure reason through the exit code (see ExecError).
func ExecInputContext(ctx context.Context, container string, uid int, env map[string]string, stdin []byte, argv ...string) ([]byte, error) {
	// -T: stdin must arrive as a binary-safe pipe, never through a pty.
	args := []string{"exec", container, "-T", "--user", strconv.Itoa(uid), "--cwd", "/"}
	args = append(args, envArgs(env)...)
	args = append(args, "--")
	args = append(args, argv...)
	cmd := execCommand(ctx, "incus", args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("incus exec %s: %w", container, ctx.Err())
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out.Bytes(), &ExecError{Container: container, Code: ee.ExitCode()}
		}
		return nil, fmt.Errorf("incus exec %s: %w", container, err)
	}
	return out.Bytes(), nil
}
