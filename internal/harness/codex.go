package harness

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lasselaakkonen/ahjo/internal/paths"
)

const (
	codexLoginCmd = "ahjo harness login codex"

	// codexRenewBefore is how much life a passed-on access token should have
	// left. Tokens last 10 days and a container can't renew its own.
	codexRenewBefore = 5 * 24 * time.Hour

	// codexScript starts codex on the login directory given as $1. Pinning
	// CODEX_HOME and file storage makes codex use the very auth.json ahjo
	// reads, whatever the shell profile or the user's config.toml says.
	codexScript = `export CODEX_HOME="$1"; exec codex -c 'cli_auth_credentials_store="file"'`
)

// Every message below is fixed text: the underlying json errors can quote
// their input, which here is token material.
var (
	errNoCodexFile     = errors.New("no Codex login file on the host; run `" + codexLoginCmd + "`")
	errCodexMalformed  = errors.New("the host's Codex auth.json is not valid JSON")
	errCodexNoLogin    = errors.New("the host's Codex auth.json does not hold a login")
	errCodexAPIKey     = errors.New("the host's Codex login is an API key, which ahjo does not pass on")
	errCodexOtherLogin = errors.New("the host's Codex login is of a kind ahjo does not recognise")
	errCodexNoExpiry   = errors.New("the host's Codex access token has no readable expiry")
	errCodexUnsafe     = errors.New("the host's Codex auth.json holds a refresh token in an unexpected place")
)

// codexLogin is the host login reduced to what may leave the host. It
// deliberately has no field for the refresh token.
type codexLogin struct {
	containerJSON []byte
	expires       time.Time
	renewable     bool // the host's file has a refresh token
	hasAPIKey     bool // the host's file also has an API key
}

func (l codexLogin) valid() bool { return time.Now().Before(l.expires) }

func (l codexLogin) fresh() bool { return time.Until(l.expires) >= codexRenewBefore }

func codexHome() (string, error) {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return d, nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".codex"), nil
}

func readCodexLogin() (codexLogin, error) {
	dir, err := codexHome()
	if err != nil {
		return codexLogin{}, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		return codexLogin{}, err
	}
	return parseCodexLogin(b)
}

// parseCodexLogin strips an auth.json for use in a container. It fails closed:
// a structure it doesn't recognise is an error, never passed through.
func parseCodexLogin(b []byte) (codexLogin, error) {
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // keep unknown numeric fields exact
	if err := dec.Decode(&doc); err != nil {
		return codexLogin{}, errCodexMalformed
	}
	if _, err := dec.Token(); err != io.EOF {
		return codexLogin{}, errCodexMalformed
	}

	tokens, _ := doc["tokens"].(map[string]any)
	access, _ := tokens["access_token"].(string)
	apiKey, _ := doc["OPENAI_API_KEY"].(string)
	if mode := doc["auth_mode"]; access == "" || (mode != nil && mode != "chatgpt") {
		return codexLogin{}, classifyOtherLogin(doc, apiKey)
	}
	refresh, isString := tokens["refresh_token"].(string)
	if !isString && tokens["refresh_token"] != nil {
		return codexLogin{}, errCodexOtherLogin
	}
	expires, err := jwtExpiry(access)
	if err != nil {
		return codexLogin{}, err
	}

	// Emptied rather than removed: codex requires the field.
	tokens["refresh_token"] = ""
	// Passing an API key on would be a second, billable credential nobody
	// agreed to share.
	if _, ok := doc["OPENAI_API_KEY"]; ok {
		doc["OPENAI_API_KEY"] = nil
	}
	if carriesRefreshToken(doc, refresh) {
		return codexLogin{}, errCodexUnsafe
	}

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return codexLogin{}, errCodexMalformed
	}
	return codexLogin{containerJSON: out.Bytes(), expires: expires, renewable: refresh != "", hasAPIKey: apiKey != ""}, nil
}

// classifyOtherLogin names what a file without a usable ChatGPT login holds.
// Anything unfamiliar counts as a login, so the user is asked before it is
// overwritten.
func classifyOtherLogin(doc map[string]any, apiKey string) error {
	if apiKey != "" {
		return errCodexAPIKey
	}
	for k, v := range doc {
		if k != "auth_mode" && k != "last_refresh" && v != nil && v != "" {
			return errCodexOtherLogin
		}
	}
	return errCodexNoLogin
}

// carriesRefreshToken looks for a refresh token left anywhere in v, either as
// the known value or under a refresh-token-like key a newer codex might add.
func carriesRefreshToken(v any, refresh string) bool {
	leaks := func(s string) bool { return refresh != "" && strings.Contains(s, refresh) }
	switch v := v.(type) {
	case string:
		return leaks(v)
	case []any:
		for _, e := range v {
			if carriesRefreshToken(e, refresh) {
				return true
			}
		}
	case map[string]any:
		for k, e := range v {
			name := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(k))
			if name == "refreshtoken" && e != nil && e != "" {
				return true
			}
			if leaks(k) || carriesRefreshToken(e, refresh) {
				return true
			}
		}
	}
	return false
}

// jwtExpiry reads a JWT's exp claim. The signature isn't checked: the token
// comes from the user's own login, and only its lifetime matters here.
func jwtExpiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errCodexNoExpiry
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, errCodexNoExpiry
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	// The upper bound rejects values time.Unix can't represent sensibly.
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 || claims.Exp > 1e11 {
		return time.Time{}, errCodexNoExpiry
	}
	return time.Unix(int64(claims.Exp), 0), nil
}

func codexContainerAuth(ctx context.Context) ([]byte, string, error) {
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	// A login that needs no renewal needs no lock, which a login in progress
	// can hold for minutes. A bad read is retried under the lock, in case the
	// file was being replaced; a missing one can't be helped by waiting.
	login, err := readCodexLogin()
	if err == nil && login.fresh() {
		return login.containerJSON, "", nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", errNoCodexFile
	}

	// Codex replaces its refresh token on every renewal, so two renewals at
	// once could log the host out. Reading again lets a waiter see the login
	// the holder just renewed, even if the wait ran out.
	lock, lockErr := lockCodexRenew(ctx)
	if lockErr == nil {
		defer lock.Close()
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}

	login, err = readCodexLogin()
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", errNoCodexFile
	}
	if err != nil {
		return nil, "", fmt.Errorf("%w; run `%s`", err, codexLoginCmd)
	}
	if login.fresh() {
		return login.containerJSON, "", nil
	}

	problem := lockErr
	if lockErr == nil {
		login, problem = renewCodexLogin(ctx, login, lock)
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
	}
	switch {
	case !login.valid() && problem != nil:
		return nil, "", fmt.Errorf("the Codex login has expired and was not renewed (%w); run `%s`", problem, codexLoginCmd)
	case !login.valid():
		return nil, "", fmt.Errorf("the Codex login has expired; run `%s`", codexLoginCmd)
	case problem != nil:
		return login.containerJSON, fmt.Sprintf(
			"could not renew the Codex login (%v); the current one works until %s. If this keeps happening, run `%s`",
			problem, login.expires.Local().Format("2006-01-02 15:04"), codexLoginCmd), nil
	}
	return login.containerJSON, "", nil
}

// renewCodexLogin returns the login to use afterwards: the renewed one, or the
// best one known plus the reason renewal failed.
func renewCodexLogin(ctx context.Context, old codexLogin, lock *os.File) (codexLogin, error) {
	if !old.renewable {
		return old, errors.New("it has no refresh token")
	}
	dir, err := codexHome()
	if err != nil {
		return old, err
	}
	renewErr := codexAppServerRenew(ctx, dir, lock)

	// The new expiry decides, not the reply: codex can answer without having
	// renewed, or renew and then fail to answer.
	now, err := readCodexLogin()
	if err != nil {
		// Codex keeps honouring the older access token after a renewal.
		if renewErr == nil {
			renewErr = fmt.Errorf("re-reading it afterwards: %w", err)
		}
		return old, renewErr
	}
	if now.expires.After(old.expires) {
		return now, nil
	}
	if renewErr == nil {
		renewErr = errors.New("codex reported success but the expiry did not change")
	}
	return now, renewErr
}

// Overridden in tests.
var (
	// codexLockWait outlasts one holder's renewal, so a waiter normally gets
	// the result instead of a warning.
	codexLockWait = codexRenewTimeout + 5*time.Second
	// After codexLockNoticeAfter, say why nothing seems to happen.
	codexLockNoticeAfter           = 1500 * time.Millisecond
	codexLockNotice      io.Writer = os.Stderr
)

// lockCodexRenew is lockfile.Acquire for the renewal lock, plus ctx. Release it
// by closing the file, never with LOCK_UN: a codex left finishing a renewal
// shares the lock, and LOCK_UN would take it away from that process too.
func lockCodexRenew(ctx context.Context) (*os.File, error) {
	path := paths.CodexRenewLockPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lockfile: %w", err)
	}
	start, noticed := time.Now(), false
	for {
		locked, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("flock: %w", err)
		}
		if locked {
			return f, nil
		}
		if !noticed && time.Since(start) >= codexLockNoticeAfter {
			fmt.Fprintln(codexLockNotice, "Waiting for another ahjo process that is using the Codex login...")
			noticed = true
		}
		if time.Since(start) > codexLockWait {
			f.Close()
			return nil, errors.New("another ahjo process is still renewing it or logging in")
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func tryLock(f *os.File) (bool, error) {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EINTR) {
		return false, nil
	}
	return err == nil, err
}
