package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lasselaakkonen/ahjo/internal/paths"
	"github.com/lasselaakkonen/ahjo/internal/tokenstore"
)

const (
	fakeModeEnv = "AHJO_TEST_FAKE_CODEX"
	// Makes this binary act as an ahjo process that renews and can be killed.
	fakeCallerEnv = "AHJO_TEST_FAKE_CALLER"
	fakeRefresh   = "fake-refresh-SECRET"
	fakeAPIKey    = "sk-fake-SECRET"
	// Every fake JWT carries this as its signature.
	fakeSig = "fakesigSECRET"
)

// TestMain doubles as the fake codex: setup puts a `codex` wrapper on PATH
// that re-executes this binary with fakeModeEnv set.
func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeModeEnv); mode != "" {
		fakeCodex(mode)
		os.Exit(0)
	}
	// Checked second: the fake codex inherits this variable from its caller.
	if os.Getenv(fakeCallerEnv) != "" {
		loginShell = []string{"/bin/bash", "-c"}
		codexHold, codexSettle = 10*time.Minute, time.Second
		_, _, _ = CodexContainerAuth(context.Background())
		os.Exit(0)
	}
	// A test that forgets setup must not reach the developer's real login.
	dir, err := os.MkdirTemp("", "ahjo-harness")
	if err != nil {
		panic(err)
	}
	// Nor depend on, or print, credentials exported in the developer's shell.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasSuffix(name, "_KEY") || strings.HasSuffix(name, "_TOKEN") {
			_ = os.Unsetenv(name)
		}
	}
	os.Setenv("HOME", dir)
	os.Setenv("CODEX_HOME", filepath.Join(dir, "codex"))
	loginShell = []string{"/bin/false"}
	runShell = func(io.Writer, string, ...string) error { return errors.New("runShell not faked") }
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func fakeCodex(mode string) {
	home := os.Getenv("CODEX_HOME")
	log, err := os.OpenFile(filepath.Join(home, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(log, strings.Join(os.Args[1:], " "))
	log.Close()
	if mode == "crash" {
		fmt.Println("panic: " + fakeRefresh)
		fmt.Fprintln(os.Stderr, fakeRefresh)
		os.Exit(3)
	}

	in := bufio.NewReader(os.Stdin)
	next := func(want string) {
		line, err := in.ReadString('\n')
		if err != nil || !strings.Contains(line, want) {
			fmt.Fprintln(os.Stderr, "unexpected input")
			os.Exit(4)
		}
	}
	next(`"method":"initialize"`)
	if mode == "noisy" {
		fmt.Println("welcome to my shell profile")
		fmt.Println(`{"method":"some/notification","params":{"pad":"` + strings.Repeat("x", 300_000) + `"}}`)
		// The server numbers its own requests, so ids can collide.
		fmt.Println(`{"id":1,"method":"server/request","params":{}}`)
		fmt.Println(`{"id":2,"method":"server/request","params":{}}`)
	}
	if mode == "stall" {
		touch(filepath.Join(home, "stalled"))
		_, _ = in.ReadString('\n') // until EOF
		return
	}
	fmt.Println(`{"id":1,"result":{}}`)
	next(`"method":"initialized"`)
	next(`"refreshToken":true`)
	if mode == "noisy" {
		fmt.Println(`{"method":"account/updated","params":{}}`)
		fmt.Println(`{"id":77,"result":{}}`)
	}
	if strings.HasPrefix(mode, "slow") {
		// Rotated but not saved, until the test says so. Quits at once on EOF
		// or a failed write, the harshest thing a real codex could do.
		go func() {
			_, _ = in.ReadString('\n')
			os.Exit(5)
		}()
		touch(filepath.Join(home, "rotated"))
		for !exists(filepath.Join(home, "release")) {
			// Lookalikes: neither is the answer to our request 2.
			if _, err := fmt.Println(`{"method":"some/notification","params":{"id":2,"result":{}}}` + "\n" +
				`{"id":2,"method":"server/request","params":{}}`); err != nil {
				os.Exit(6)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	switch mode {
	case "hang":
		time.Sleep(time.Minute)
	case "error":
		fmt.Println(`{"id":2,"error":{"code":-32603,"message":"bad ` + fakeRefresh + `"}}`)
		return
	case "slowerror":
		fmt.Println(`{"error":{"code":-32603,"message":"no"},"id":2}`)
		time.Sleep(time.Minute) // until EOF
	case "lie":
	default:
		time.Sleep(50 * time.Millisecond) // widen the window for concurrent callers
		doc := authDoc(10 * 24 * time.Hour)
		doc["renewed"] = true
		b, _ := json.Marshal(doc)
		if err := os.WriteFile(filepath.Join(home, "auth.json"), b, 0o600); err != nil {
			panic(err)
		}
	}
	if mode != "silent" {
		fmt.Println(`{"id":2,"result":{"account":{}}}`)
	}
	if mode == "slow" {
		time.Sleep(time.Minute) // until EOF
	}
}

func touch(path string) {
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		panic(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func fakeJWT(expiresIn time.Duration) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." +
		enc(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(expiresIn).Unix())) + "." + fakeSig
}

func authDoc(expiresIn time.Duration) map[string]any {
	return map[string]any{
		"auth_mode":      "chatgpt",
		"OPENAI_API_KEY": nil,
		"last_refresh":   "2026-12-31T00:00:00Z",
		"tokens": map[string]any{
			"id_token": "id", "account_id": "acct",
			"access_token": fakeJWT(expiresIn), "refresh_token": fakeRefresh,
		},
	}
}

func set[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// setup gives the test its own HOME, CODEX_HOME and fake codex.
func setup(t *testing.T, mode string) (codexDir string) {
	t.Helper()
	home, bin := t.TempDir(), t.TempDir()
	codexDir = filepath.Join(home, "codex-home")
	if err := os.Mkdir(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := fmt.Sprintf("#!/bin/sh\nGORACE=atexit_sleep_ms=0 %s='%s' exec '%s' \"$@\"\n", fakeModeEnv, mode, self)
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	set(t, &loginShell, []string{"/bin/bash", "-c"})
	set(t, &codexRenewTimeout, 20*time.Second)
	set(t, &codexLockWait, 20*time.Second)
	return codexDir
}

func writeAuth(t *testing.T, dir string, doc any) {
	t.Helper()
	b, ok := doc.(string)
	if !ok {
		j, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		b = string(j)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
}

func calls(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func assertNoSecret(t *testing.T, s string) {
	t.Helper()
	for _, secret := range []string{fakeRefresh, fakeAPIKey, fakeSig, "SECRET"} {
		if strings.Contains(s, secret) {
			t.Errorf("secret %q leaked in %q", secret, s)
		}
	}
}

// decodeExact decodes without rounding large numbers.
func decodeExact(t *testing.T, b []byte) (v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestParseStripsAndKeepsUnknownFields(t *testing.T) {
	doc := authDoc(time.Hour)
	doc["OPENAI_API_KEY"] = fakeAPIKey
	doc["future"] = map[string]any{"big": json.Number("12345678901234567890"), "html": "<&>"}
	doc["tokens"].(map[string]any)["new_field"] = "kept"
	b, _ := json.Marshal(doc)

	login, err := parseCodexLogin(b)
	if err != nil {
		t.Fatal(err)
	}
	doc["OPENAI_API_KEY"] = nil
	doc["tokens"].(map[string]any)["refresh_token"] = ""
	want, _ := json.Marshal(doc)
	if got := decodeExact(t, login.containerJSON); !reflect.DeepEqual(got, decodeExact(t, want)) {
		t.Errorf("got  %v\nwant %s", got, want)
	}
	if !login.renewable {
		t.Error("renewable = false")
	}
}

func TestParseFailsClosed(t *testing.T) {
	with := func(f func(doc, tokens map[string]any)) string {
		doc := authDoc(24 * 9 * time.Hour)
		f(doc, doc["tokens"].(map[string]any))
		b, _ := json.Marshal(doc)
		return string(b)
	}
	good := with(func(_, _ map[string]any) {})
	for name, in := range map[string]string{
		"empty":            "",
		"truncated":        good[:len(good)-10],
		"trailing data":    good + good,
		"null":             "null",
		"array":            "[]",
		"bare secret":      fakeRefresh,
		"no tokens":        `{"OPENAI_API_KEY":"` + fakeAPIKey + `"}`,
		"tokens is string": `{"tokens":"` + fakeRefresh + `"}`,
		"api key mode":     with(func(d, _ map[string]any) { d["auth_mode"] = "apikey" }),
		"no access token":  with(func(_, k map[string]any) { delete(k, "access_token") }),
		"access not a JWT": with(func(_, k map[string]any) { k["access_token"] = fakeSig }),
		"access no exp":    with(func(_, k map[string]any) { k["access_token"] = "e30.e30." + fakeSig }),
		"refresh not text": with(func(_, k map[string]any) { k["refresh_token"] = []string{fakeRefresh} }),
		"refresh copied":   with(func(d, _ map[string]any) { d["x"] = []any{"a " + fakeRefresh} }),
		"refresh as key":   with(func(d, _ map[string]any) { d[fakeRefresh] = 1 }),
		"another refresh":  with(func(d, _ map[string]any) { d["x"] = map[string]any{"refreshToken": "other"} }),
		"refresh in case":  with(func(_, k map[string]any) { k["Refresh_Token"] = "other" }),
	} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t, "ok")
			writeAuth(t, dir, in)
			got, warning, err := CodexContainerAuth(context.Background())
			if err == nil || got != nil || warning != "" {
				t.Fatalf("got %d bytes, warning %q, err %v; want only an error", len(got), warning, err)
			}
			if !strings.Contains(err.Error(), codexLoginCmd) {
				t.Errorf("error doesn't name the fix: %v", err)
			}
			assertNoSecret(t, err.Error())
			assertNoSecret(t, Host(Codex).Detail)
			if c := calls(t, dir); c != nil {
				t.Errorf("codex was run: %v", c)
			}
		})
	}
}

func TestCodexContainerAuth(t *testing.T) {
	const day = 24 * time.Hour
	for _, tc := range []struct {
		name, mode string
		left       time.Duration
		noRefresh  bool
		calls      int
		renewed    bool
		warning    string // substring; empty means none
		err        string // substring; empty means none
	}{
		{name: "over 5 days is left alone", mode: "ok", left: 5*day + time.Hour},
		{name: "under 5 days renews", mode: "ok", left: 5*day - time.Hour, calls: 1, renewed: true},
		{name: "expired renews", mode: "ok", left: -day, calls: 1, renewed: true},
		{name: "notifications are skipped", mode: "noisy", left: day, calls: 1, renewed: true},
		{name: "renewed without a reply", mode: "silent", left: day, calls: 1, renewed: true},
		{name: "refused, still valid", mode: "error", left: day, calls: 1, warning: "refused"},
		{name: "refused, expired", mode: "error", left: -day, calls: 1, err: "refused"},
		{name: "crash, still valid", mode: "crash", left: day, calls: 1, warning: "app-server exited"},
		{name: "crash, expired", mode: "crash", left: -day, calls: 1, err: "app-server exited"},
		{name: "success reply isn't trusted", mode: "lie", left: day, calls: 1, warning: "did not change"},
		{name: "nothing to renew with", mode: "ok", left: day, noRefresh: true, warning: "no refresh token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t, tc.mode)
			doc := authDoc(tc.left)
			if tc.noRefresh {
				doc["tokens"].(map[string]any)["refresh_token"] = ""
			}
			writeAuth(t, dir, doc)

			got, warning, err := CodexContainerAuth(context.Background())
			assertNoSecret(t, warning)
			if n := len(calls(t, dir)); n != tc.calls {
				t.Errorf("codex ran %d times, want %d", n, tc.calls)
			}
			for _, c := range calls(t, dir) {
				assertNoSecret(t, c)
			}
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), codexLoginCmd) {
					t.Fatalf("err = %v, want %q and the login command", err, tc.err)
				}
				assertNoSecret(t, err.Error())
				if got != nil {
					t.Error("returned a login along with the error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (tc.warning == "") != (warning == "") || !strings.Contains(warning, tc.warning) {
				t.Errorf("warning = %q, want %q", warning, tc.warning)
			}
			if bytes.Contains(got, []byte(fakeRefresh)) {
				t.Error("refresh token passed on")
			}
			var out map[string]any
			if err := json.Unmarshal(got, &out); err != nil {
				t.Fatal(err)
			}
			if (out["renewed"] == true) != tc.renewed {
				t.Errorf("renewed = %v, want %v", out["renewed"], tc.renewed)
			}
		})
	}
}

func TestRenewTimeout(t *testing.T) {
	for name, left := range map[string]time.Duration{"valid": 24 * time.Hour, "expired": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t, "hang")
			set(t, &codexRenewTimeout, 500*time.Millisecond)
			set(t, &codexHold, time.Second)
			writeAuth(t, dir, authDoc(left))
			start := time.Now()
			got, warning, err := CodexContainerAuth(context.Background())
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("took %s", d)
			}
			if left > 0 {
				if err != nil || got == nil || !strings.Contains(warning, "in time") {
					t.Errorf("got %d bytes, %q, %v", len(got), warning, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "in time") {
				t.Errorf("err = %v", err)
			}
			// This codex ignores EOF, so only the SIGKILL fallback ends it.
			waitFor(t, "the stuck codex to be killed", renewLockFree)
		})
	}
}

func TestNoLoginFile(t *testing.T) {
	setup(t, "ok")
	if _, _, err := CodexContainerAuth(context.Background()); err == nil || !strings.Contains(err.Error(), codexLoginCmd) {
		t.Errorf("err = %v", err)
	}
}

func TestConcurrentCallersRenewOnce(t *testing.T) {
	dir := setup(t, "ok")
	writeAuth(t, dir, authDoc(time.Hour))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, warning, err := CodexContainerAuth(context.Background())
			if err != nil || warning != "" || !bytes.Contains(got, []byte(`"renewed": true`)) {
				t.Errorf("warning %q, err %v", warning, err)
			}
		})
	}
	wg.Wait()
	if c := calls(t, dir); len(c) != 1 {
		t.Errorf("codex ran %d times, want 1", len(c))
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func renewLockFree() bool {
	f, err := os.OpenFile(paths.CodexRenewLockPath(), os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	ok, _ := tryLock(f)
	return ok
}

// finishSlowSave checks that a codex abandoned between rotation and save still
// holds the lock, completes the save, and then goes away.
func finishSlowSave(t *testing.T, dir string) {
	t.Helper()
	time.Sleep(200 * time.Millisecond) // long enough for a kill, EOF or EPIPE to land
	if renewLockFree() {
		t.Fatal("lock released while codex was still saving")
	}
	touch(filepath.Join(dir, "release"))
	waitFor(t, "the save", func() bool {
		login, err := readCodexLogin()
		return err == nil && login.fresh()
	})
	waitFor(t, "the lock to be released", renewLockFree)
}

func TestSlowSaveSurvivesCancel(t *testing.T) {
	dir := setup(t, "slow")
	writeAuth(t, dir, authDoc(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := CodexContainerAuth(ctx)
		done <- err
	}()
	waitFor(t, "rotation", func() bool { return exists(filepath.Join(dir, "rotated")) })
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop the wait")
	}
	finishSlowSave(t, dir)
}

func TestSlowSaveSurvivesTimeout(t *testing.T) {
	dir := setup(t, "slow")
	set(t, &codexRenewTimeout, 3*time.Second)
	writeAuth(t, dir, authDoc(time.Hour))
	got, warning, err := CodexContainerAuth(context.Background())
	if err != nil || got == nil || !strings.Contains(warning, "in time") {
		t.Errorf("got %d bytes, %q, %v", len(got), warning, err)
	}
	if !exists(filepath.Join(dir, "rotated")) {
		t.Fatal("timed out before rotation; the test proves nothing")
	}
	finishSlowSave(t, dir)
}

// interruptAhjo runs a renewal in a separate ahjo process and, once codex has
// created the file reached, does what Ctrl-C in a terminal does: SIGINT to
// ahjo's whole process group, which ends ahjo.
func interruptAhjo(t *testing.T, dir, reached string) {
	t.Helper()
	writeAuth(t, dir, authDoc(time.Hour))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ahjo := exec.Command(self)
	ahjo.Env = append(os.Environ(), fakeCallerEnv+"=1")
	ahjo.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := ahjo.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, reached, func() bool { return exists(filepath.Join(dir, reached)) })
	if err := syscall.Kill(-ahjo.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = ahjo.Wait()
}

// The caller process uses a hold far longer than waitFor allows, so these also
// prove that the lock goes as soon as codex is done, not when the hold ends.
func TestSlowSaveSurvivesAhjoExit(t *testing.T) {
	dir := setup(t, "slow")
	interruptAhjo(t, dir, "rotated")
	finishSlowSave(t, dir)
}

func TestLockReleasedAfterRefusalWithoutAhjo(t *testing.T) {
	dir := setup(t, "slowerror")
	interruptAhjo(t, dir, "rotated")
	if renewLockFree() {
		t.Fatal("lock released before codex answered")
	}
	touch(filepath.Join(dir, "release"))
	waitFor(t, "the lock to be released", renewLockFree)
}

func TestLockReleasedWhenNeverAsked(t *testing.T) {
	dir := setup(t, "stall")
	interruptAhjo(t, dir, "stalled")
	waitFor(t, "the lock to be released", renewLockFree)
}

func holdRenewLock(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(paths.AhjoDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(paths.CodexRenewLockPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
}

func TestLockHeldTooLong(t *testing.T) {
	dir := setup(t, "ok")
	holdRenewLock(t)
	set(t, &codexLockWait, 100*time.Millisecond)

	writeAuth(t, dir, authDoc(time.Hour))
	got, warning, err := CodexContainerAuth(context.Background())
	if err != nil || got == nil || !strings.Contains(warning, "another ahjo process") {
		t.Errorf("valid: got %d bytes, %q, %v", len(got), warning, err)
	}
	writeAuth(t, dir, authDoc(-time.Hour))
	if _, _, err := CodexContainerAuth(context.Background()); err == nil || !strings.Contains(err.Error(), codexLoginCmd) {
		t.Errorf("expired: err = %v", err)
	}
	if c := calls(t, dir); c != nil {
		t.Errorf("renewed without the lock: %v", c)
	}
}

func TestFreshLoginNeedsNoLock(t *testing.T) {
	dir := setup(t, "ok")
	holdRenewLock(t)
	set(t, &codexLockWait, time.Hour)
	writeAuth(t, dir, authDoc(9*24*time.Hour))
	got, warning, err := CodexContainerAuth(context.Background())
	if err != nil || got == nil || warning != "" {
		t.Errorf("got %d bytes, %q, %v", len(got), warning, err)
	}
}

// writerFunc lets a test act at the moment the waiting notice is printed.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The holder saves a new login but keeps the lock: a waiter should use it
// without warning, and should have said once why it was waiting.
func TestLoginRenewedDuringWait(t *testing.T) {
	dir := setup(t, "ok")
	holdRenewLock(t)
	writeAuth(t, dir, authDoc(time.Hour))
	notices := 0
	set(t, &codexLockWait, 200*time.Millisecond)
	set(t, &codexLockNoticeAfter, 0)
	set[io.Writer](t, &codexLockNotice, writerFunc(func(p []byte) (int, error) {
		notices++
		writeAuth(t, dir, authDoc(9*24*time.Hour))
		return len(p), nil
	}))
	got, warning, err := CodexContainerAuth(context.Background())
	if err != nil || got == nil || warning != "" {
		t.Errorf("got %d bytes, %q, %v", len(got), warning, err)
	}
	if notices != 1 {
		t.Errorf("%d notices, want 1", notices)
	}
}

func TestLockWaitHonoursContext(t *testing.T) {
	dir := setup(t, "ok")
	holdRenewLock(t)
	writeAuth(t, dir, authDoc(time.Hour))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := CodexContainerAuth(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}

func TestHostCodex(t *testing.T) {
	apiKey := map[string]any{"OPENAI_API_KEY": fakeAPIKey}
	unrenewable := authDoc(-time.Hour)
	unrenewable["tokens"].(map[string]any)["refresh_token"] = ""
	expiredWithKey := authDoc(-time.Hour)
	expiredWithKey["OPENAI_API_KEY"] = fakeAPIKey
	expiredWithKey["tokens"].(map[string]any)["refresh_token"] = ""
	apiKeyMode := authDoc(time.Hour)
	apiKeyMode["auth_mode"], apiKeyMode["OPENAI_API_KEY"] = "apikey", fakeAPIKey
	for _, tc := range []struct {
		name      string
		installed bool
		doc       any
		loggedIn  bool
		expiry    bool
		detail    string
		replaces  bool
	}{
		{"absent", false, nil, false, false, "not installed", false},
		{"keyring login", true, nil, false, false, "keyring", false},
		{"logged in", true, authDoc(time.Hour), true, true, "", false},
		{"expired but renewable", true, authDoc(-time.Hour), true, true, "renews", false},
		{"expired, no codex to renew it", false, authDoc(-time.Hour), false, true, codexLoginCmd, false},
		{"expired, no refresh token", true, unrenewable, false, true, codexLoginCmd, false},
		{"expired, with an API key", true, expiredWithKey, false, true, "API key", true},
		{"API key only", true, apiKey, false, false, "API key", true},
		{"API key mode, codex missing", false, apiKeyMode, false, false, "API key", true},
		{"unfamiliar login", true, map[string]any{"new_login": map[string]any{"k": "v"}}, false, false, "recognise", true},
		{"file without a login", true, map[string]any{"OPENAI_API_KEY": nil}, false, false, "does not hold a login", false},
		{"unreadable file", true, "{", false, false, "not valid JSON", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t, "ok")
			if !tc.installed {
				t.Setenv("PATH", t.TempDir())
			}
			if tc.doc != nil {
				writeAuth(t, dir, tc.doc)
			}
			st := Host(Codex)
			if st.Installed != tc.installed || st.LoggedIn != tc.loggedIn || st.ExpiresAt.IsZero() == tc.expiry ||
				st.ReplacesLogin != tc.replaces ||
				!strings.Contains(st.Detail, tc.detail) || (tc.detail == "" && st.Detail != "") {
				t.Errorf("got %+v", st)
			}
			assertNoSecret(t, st.Detail)
		})
	}
}

func TestHostCodexAPIKeyBesideLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		left time.Duration
		key  any
		want bool
	}{
		"valid, with key":     {time.Hour, fakeAPIKey, true},
		"renewable, with key": {-time.Hour, fakeAPIKey, true},
		"no key":              {time.Hour, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t, "ok")
			doc := authDoc(tc.left)
			doc["OPENAI_API_KEY"] = tc.key
			writeAuth(t, dir, doc)
			st := Host(Codex)
			if !st.LoggedIn || st.ReplacesLogin || st.ReplacesAPIKey != tc.want {
				t.Errorf("got %+v", st)
			}
		})
	}
}

// LoggedIn runs on every `ahjo top` tick, so it must start nothing and leave
// the login alone, even one that is due for renewal.
func TestLoggedInOnlyReadsFiles(t *testing.T) {
	dir := setup(t, "ok")
	marker := filepath.Join(t.TempDir(), "started")
	set(t, &loginShell, []string{"/usr/bin/touch", marker})
	t.Setenv(tokenstore.TokenEnv, "")

	for _, h := range All() {
		if LoggedIn(h.ID) {
			t.Errorf("%s logged in without a login", h.ID)
		}
	}
	if LoggedIn("zzz") {
		t.Error("unknown harness logged in")
	}

	writeAuth(t, dir, authDoc(-time.Hour))
	before, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !LoggedIn(Codex) {
		t.Error("renewable Codex login not reported")
	}
	after, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("auth.json changed (%v)", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a login shell was started: %v", err)
	}
	if c := calls(t, dir); c != nil {
		t.Errorf("codex was run: %q", c)
	}
}

func TestHostClaude(t *testing.T) {
	setup(t, "ok")
	t.Setenv(tokenstore.TokenEnv, "")
	if st := Host(Claude); st.LoggedIn || !strings.Contains(st.Detail, "ahjo init") {
		t.Errorf("got %+v", st)
	}
	if err := tokenstore.SetToken(fakeAPIKey); err != nil {
		t.Fatal(err)
	}
	st := Host(Claude)
	if !st.LoggedIn {
		t.Errorf("got %+v", st)
	}
	assertNoSecret(t, st.Detail)
}

func TestInstallHost(t *testing.T) {
	setup(t, "ok")
	var argv []string
	set(t, &runShell, func(_ io.Writer, _ string, a ...string) error { argv = a; return nil })
	if err := InstallHost(io.Discard, Codex); err != nil {
		t.Fatal(err)
	}
	want := "set -o pipefail; curl -fsSL https://chatgpt.com/codex/install.sh | CODEX_NON_INTERACTIVE=1 sh"
	if argv[2] != want {
		t.Errorf("ran %q", argv[2])
	}
	t.Setenv("PATH", t.TempDir())
	if err := InstallHost(io.Discard, Claude); err == nil || !strings.Contains(err.Error(), "PATH") {
		t.Errorf("missing binary after install: err = %v", err)
	}
	if want := "set -o pipefail; curl -fsSL https://claude.ai/install.sh | bash"; argv[2] != want {
		t.Errorf("ran %q", argv[2])
	}
}

func TestLoginHost(t *testing.T) {
	dir := setup(t, "ok")
	if err := LoginHost(io.Discard, Claude); err == nil || !strings.Contains(err.Error(), "ahjo init") {
		t.Errorf("claude: err = %v", err)
	}

	var out bytes.Buffer
	var argv []string
	set(t, &runShell, func(_ io.Writer, _ string, a ...string) error {
		if !strings.Contains(out.String(), "Device code login must be enabled") {
			t.Error("the ChatGPT setting must be mentioned before codex starts")
		}
		if renewLockFree() {
			t.Error("the renewal lock must be held during login")
		}
		argv = a
		return nil
	})
	if err := LoginHost(&out, Codex); err == nil {
		t.Error("a login that left no file should be an error")
	}
	writeAuth(t, dir, authDoc(time.Hour))
	if err := LoginHost(&out, Codex); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(argv[2], `codex -c 'cli_auth_credentials_store="file"' login --device-auth`) || argv[len(argv)-1] != dir {
		t.Errorf("argv = %q", argv)
	}
}

func TestLoginHostWaitsForRenewal(t *testing.T) {
	setup(t, "ok")
	holdRenewLock(t)
	set(t, &codexLockWait, 100*time.Millisecond)
	set(t, &runShell, func(io.Writer, string, ...string) error {
		t.Error("logged in while a renewal was running")
		return nil
	})
	if err := LoginHost(io.Discard, Codex); err == nil || !strings.Contains(err.Error(), "another ahjo process") {
		t.Errorf("err = %v", err)
	}
}
