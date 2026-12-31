package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// Overridden in tests.
var (
	// codexRenewTimeout bounds how long a caller waits, not how long codex runs.
	codexRenewTimeout = 30 * time.Second
	// codexExitGrace is how long to wait for codex to exit after it answered.
	codexExitGrace = 2 * time.Second
	// codexHold bounds each stage of codexSupervisor's watchdog while a renewal
	// may be unsaved; codexSettle is the short wait for when none is. Both are
	// whole seconds.
	codexHold   = time.Minute
	codexSettle = 5 * time.Second
)

// codexSupervisor runs "$@" (codex) so that nothing that happens to ahjo can
// cut it short. Between OpenAI replacing the refresh token and codex saving
// the new one, killing codex loses the host's login.
//
//	fd 3: write end of codex's stdin. Codex may quit at EOF, so the watchdog
//	      keeps this open after ahjo is gone.
//	fd 4: the locked renewal lock. A flock lasts until every copy of its
//	      descriptor is closed, so it is held for as long as codex runs.
//	fd 5: ahjo writes a line here just before it requests the renewal, and
//	      another once codex has answered, by when the login is saved.
//	fd 6: codex's output. If ahjo goes away in between, the watchdog looks for
//	      the answer itself. It matches only the exact form codex writes: a
//	      missed answer costs time, but a false one could cost the login.
//
// codex gets EOF once it has answered, soon after ahjo leaves without having
// asked, or else when $hold runs out. SIGKILL is the fallback for a codex that
// ignores that. codex runs without these descriptors, because a daemon started
// by the user's shell profile would otherwise keep the lock forever.
const codexSupervisor = `hold=$1 settle=$2; shift 2
{
  rest=$hold
  if read -r -t "$hold" _ <&5; then
    if read -r -t "$hold" _ <&5; then
      rest=$settle
    else
      end=$((SECONDS + hold)) line=
      while [ "$SECONDS" -lt "$end" ]; do
        if ! IFS= read -r part <&6; then
          line=$line$part
          sleep 0.2
          continue
        fi
        case $line$part in
          '{"id":2,"result":'* | '{"error":'*',"id":2}') rest=$settle; break ;;
        esac
        line=
      done
    fi
  else
    sleep "$settle"
  fi
  exec 3>&-
  sleep "$rest"
  kill -KILL 0
} 4>&- &
exec 3>&- 5<&- 6<&-
"$@" 4>&-
kill -TERM 0`

// codexAppServerRenew makes codex renew the login in dir. codex has no renew
// command; its app-server does it when asked to read the account with
// refreshToken set. Errors never quote codex's output, which may hold tokens.
//
// When ctx ends or time runs out only the waiting stops: codex carries on in
// its own session, holding lock, until it has saved the login.
func codexAppServerRenew(parent context.Context, dir string, lock *os.File) error {
	ctx, cancel := context.WithTimeout(parent, codexRenewTimeout)
	defer cancel()

	// A file rather than a pipe: writing to it can neither fail nor block when
	// nobody reads any more. Unlinked at once, as the reply names the account.
	out, err := os.CreateTemp("", "ahjo-codex-")
	if err != nil {
		return err
	}
	outR, err := os.Open(out.Name()) // its own offset, for the supervisor
	_ = os.Remove(out.Name())
	if err != nil {
		out.Close()
		return err
	}
	defer outR.Close()
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		out.Close()
		return err
	}
	statusR, statusW, err := os.Pipe()
	if err != nil {
		out.Close()
		stdinR.Close()
		stdinW.Close()
		return err
	}

	seconds := func(d time.Duration) string { return strconv.Itoa(int(d.Seconds())) }
	args := append([]string{"-c", codexSupervisor, "ahjo-codex-renew", seconds(codexHold), seconds(codexSettle)},
		shellArgv(codexScript+" app-server", dir)...)
	cmd := exec.Command("bash", args...)
	cmd.Stdin, cmd.Stdout = stdinR, out
	cmd.ExtraFiles = []*os.File{stdinW, lock, statusR, outR}
	// Its own session, out of reach of the terminal's Ctrl-C and hangup.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	stdinR.Close()
	statusR.Close()
	if err != nil {
		out.Close()
		stdinW.Close()
		statusW.Close()
		return fmt.Errorf("start codex app-server: %w", err)
	}

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait() // the supervisor always ends by a signal
		close(exited)
	}()
	result := make(chan error, 1)
	grace := codexExitGrace
	go func() {
		defer out.Close()
		err := codexRenewExchange(ctx, stdinW, statusW, bufio.NewReader(&tailReader{f: out, exited: exited}))
		stdinW.Close()
		statusW.Close()
		select {
		case <-exited:
		case <-time.After(grace):
		}
		result <- err
	}()

	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return errors.New("codex app-server did not answer in time")
	}
}

// tailReader reads a file another process is still appending to, reporting EOF
// once that process has exited.
type tailReader struct {
	f      *os.File
	off    int64
	exited <-chan struct{}
}

func (t *tailReader) Read(p []byte) (int, error) {
	for {
		// Checked before reading, so output written just before exit is seen.
		var last bool
		select {
		case <-t.exited:
			last = true
		default:
		}
		// ReadAt, because the child shares this descriptor's file offset.
		n, err := t.f.ReadAt(p, t.off)
		t.off += int64(n)
		if n > 0 {
			return n, nil
		}
		if last || err != io.EOF {
			return 0, err
		}
		select {
		case <-t.exited:
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// codexRenewExchange returns once codex has answered the renewal request or
// exited. ctx only stops it from requesting a renewal nobody waits for. status
// is codexSupervisor's fd 5.
func codexRenewExchange(ctx context.Context, w, status io.Writer, r *bufio.Reader) error {
	send := func(w io.Writer, msg string) error {
		if _, err := io.WriteString(w, msg+"\n"); err != nil {
			return errors.New("codex app-server exited early")
		}
		return nil
	}
	if err := send(w, `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"ahjo","version":"0"}}}`); err != nil {
		return err
	}
	if _, err := awaitReply(r, "1"); err != nil {
		return err
	}
	if err := send(w, `{"method":"initialized"}`); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Before the request, so the supervisor never takes a renewal for idleness.
	if err := send(status, "asked"); err != nil {
		return err
	}
	if err := send(w, `{"id":2,"method":"account/read","params":{"refreshToken":true}}`); err != nil {
		return err
	}
	answered, err := awaitReply(r, "2")
	if answered {
		_ = send(status, "answered") // fails only if the supervisor is gone
	}
	return err
}

// awaitReply skips everything but the reply to request id: notifications,
// shell profile output, and the server's own requests, whose ids are numbered
// independently of ours. Lines have no length limit, unlike bufio.Scanner.
func awaitReply(r *bufio.Reader, id string) (answered bool, err error) {
	for {
		line, err := r.ReadBytes('\n')
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &msg) == nil && msg.Method == "" && string(bytes.TrimSpace(msg.ID)) == id {
			if msg.Error != nil {
				return true, fmt.Errorf("codex app-server refused the request (code %d)", msg.Error.Code)
			}
			return true, nil
		}
		if err != nil {
			return false, errors.New("codex app-server exited without answering")
		}
	}
}
