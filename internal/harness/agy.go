package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/lasselaakkonen/ahjo/internal/lima"
)

// agy keeps its login in these files under agyHome. The first two are JSON of
// the same shape; the session file is opaque.
//
//   - Without a D-Bus session a login writes unified + session, and needs both.
//   - With D-Bus but no secret service it reads the plain file, and ignores the
//     other two when that one is missing. A refresh writes the new access token
//     to unified and leaves the plain file as it was.
//
// The plain file alone works in both environments, also when its access token
// has expired, so it is the only one ahjo passes to containers.
const (
	agyPlainFile   = "antigravity-oauth-token"
	agyUnifiedFile = agyPlainFile + "-unified"
	agySessionFile = agyUnifiedFile + "-session"
)

const (
	agyLoginCmd = "ahjo harness login agy"

	agyKeyringDetail = "the login is in the system keyring, which ahjo can't copy; stop the keyring service " +
		"(gnome-keyring-daemon, for example) and run `" + agyLoginCmd + "`, so that agy saves it to a file"
)

// Fixed text, for the same reason as the Codex errors: no login ever leaks
// through a quoted json error.
var (
	errNoAgyFile    = errors.New("no Antigravity login file on the host; run `" + agyLoginCmd + "`")
	errAgyMalformed = errors.New("the host's Antigravity login file is not valid JSON")
	errAgyNoLogin   = errors.New("the host's Antigravity login file does not hold a login ahjo recognises")
	errAgyNoSession = errors.New("the host's Antigravity login is incomplete (its session file is missing)")
)

func agyHome() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".gemini", "antigravity-cli"), nil
}

// agyFile is one login file, exactly as agy wrote it.
type agyFile struct {
	json     []byte
	refresh  string // identifies the login: Google doesn't rotate it
	modified time.Time
}

func readAgyFile(path string) (agyFile, error) {
	st, err := os.Stat(path)
	if err != nil {
		return agyFile{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return agyFile{}, err
	}
	var doc struct {
		Token struct {
			Refresh string `json:"refresh_token"`
		} `json:"token"`
	}
	if !json.Valid(b) {
		return agyFile{}, errAgyMalformed
	}
	if json.Unmarshal(b, &doc) != nil || doc.Token.Refresh == "" {
		return agyFile{}, errAgyNoLogin
	}
	return agyFile{json: b, refresh: doc.Token.Refresh, modified: st.ModTime()}, nil
}

// readAgyLogin picks the host login to pass on, reading files only. The host
// may hold leftovers of an earlier login, possibly to another account:
//
//   - The unified file counts only with its session file beside it. Without
//     one agy can't use it as a login, so it is at most a refreshed copy of
//     the plain file.
//   - When both hold the same login (the same refresh token), the plain one is
//     used. Its access token may be older, but agy refreshes that itself.
//   - When they hold different logins, the most recently written one wins:
//     that is the login made, or used, last. ambiguous reports this case.
func readAgyLogin() (login agyFile, ambiguous bool, err error) {
	dir, err := agyHome()
	if err != nil {
		return agyFile{}, false, err
	}
	plain, plainErr := readAgyFile(filepath.Join(dir, agyPlainFile))
	unified, unifiedErr := readAgyFile(filepath.Join(dir, agyUnifiedFile))
	if unifiedErr == nil {
		if st, err := os.Stat(filepath.Join(dir, agySessionFile)); err != nil || st.Size() == 0 {
			unifiedErr = errAgyNoSession
		}
	}
	switch {
	case plainErr == nil && unifiedErr == nil:
		if plain.refresh == unified.refresh {
			return plain, false, nil
		}
		if unified.modified.After(plain.modified) {
			return unified, true, nil
		}
		return plain, true, nil
	case plainErr == nil:
		return plain, false, nil
	case unifiedErr == nil:
		return unified, false, nil
	case errors.Is(plainErr, os.ErrNotExist):
		return agyFile{}, false, unifiedErr // not-exist when there is no login at all
	}
	return agyFile{}, false, plainErr
}

// agyHostStatus only reads files, so that it is cheap enough to poll.
func agyHostStatus(st *HostStatus) {
	_, ambiguous, err := readAgyLogin()
	switch {
	case errors.Is(err, os.ErrNotExist):
		if st.Installed {
			st.Detail = "no login file; run `" + agyLoginCmd + "`"
		}
	case err != nil:
		st.Detail = fmt.Sprintf("%v; run `%s`", err, agyLoginCmd)
	default:
		st.LoggedIn = true
		if ambiguous {
			st.Detail = "the login files hold two different logins; ahjo uses the most recent one. To choose the account, run `" + agyLoginCmd + "`"
		}
	}
}

// agyKeyringLogin reports whether agy itself says it is logged in. Asked only
// when no usable login file exists, so a yes means a secret service holds it.
func agyKeyringLogin() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	argv := shellArgv("exec agy login --status")
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	return cmd.Run() == nil
}

func loginAgy(out io.Writer) error {
	before := agyFilesState()
	if err := runShell(out, "", shellArgv("exec agy login --no-browser")...); err != nil {
		return fmt.Errorf("agy login: %w", err)
	}
	if _, _, err := readAgyLogin(); err != nil {
		if agyKeyringLogin() {
			return errors.New("agy login finished, but " + agyKeyringDetail)
		}
		if errors.Is(err, os.ErrNotExist) {
			err = errors.New("no login file was written")
		}
		return fmt.Errorf("agy login finished, but left no login ahjo can use: %w", err)
	}
	if agyFilesState() == before {
		// Stale files would otherwise pass for the new login.
		fmt.Fprintln(out, "  note: the Antigravity login files did not change, so containers get the login they already held.\n"+
			"  If you meant to switch accounts, run `agy logout` on this host first, then `"+agyLoginCmd+"`. If they still\n"+
			"  don't change, the new login is in the system keyring, which ahjo can't copy.")
	}
	return nil
}

// agyFilesState changes whenever agy writes one of the login files.
func agyFilesState() string {
	dir, err := agyHome()
	if err != nil {
		return ""
	}
	var s string
	for _, name := range []string{agyPlainFile, agyUnifiedFile, agySessionFile} {
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil {
			s += fmt.Sprintf("%s %d %d\n", name, st.ModTime().UnixNano(), st.Size())
		}
	}
	return s
}

// AgyContainerLogin returns the login file to place in a container. Unlike
// Codex's it includes the refresh token: agy can't work without one, and using
// it doesn't invalidate the other copies. An error never contains a secret.
func AgyContainerLogin() ([]byte, error) {
	login, _, err := readAgyLogin()
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, errNoAgyFile
	case err != nil:
		return nil, fmt.Errorf("%w; run `%s`", err, agyLoginCmd)
	}
	return login.json, nil
}

// AgyOnboarding returns the onboarding.json to pass to containers, or "" when
// the user has not completed agy's first-run wizard on this host. The wizard
// asks for consent to terms and data use, which only the user can give, so
// anything but a clear "completed" counts as not completed.
func AgyOnboarding() string {
	dir, err := agyHome()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, "cache", "onboarding.json"))
	if err != nil {
		return ""
	}
	// Just these three: nothing else in the file is known to be safe to share.
	var o struct {
		Consumer   bool `json:"consumerOnboardingComplete"`
		Enterprise bool `json:"enterpriseOnboardingComplete"`
		Complete   bool `json:"onboardingComplete"`
	}
	if json.Unmarshal(bytes.TrimSpace(b), &o) != nil || !o.Complete {
		return ""
	}
	out, err := json.Marshal(o)
	if err != nil {
		return ""
	}
	return string(out)
}

// FirstRunHint returns advice for after id is set up on the host, or "".
func FirstRunHint(id ID) string {
	if id != Agy || AgyOnboarding() != "" {
		return ""
	}
	run := "Run `agy` here once"
	if lima.IsGuest() {
		run = "Run `limactl shell ahjo -- bash -lc agy` on your Mac once"
	}
	return "Antigravity's first-run wizard (theme, Google's terms, data collection) is not completed on this host.\n" +
		"  " + run + " to go through it. Otherwise each container asks when you run `ahjo agy`."
}
