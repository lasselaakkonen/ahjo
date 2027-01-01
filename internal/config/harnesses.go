package config

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/lasselaakkonen/ahjo/internal/paths"
)

// listAssignment matches the top-level `<key> = [...]` assignment, which may
// span lines.
func listAssignment(key string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^[ \t]*` + regexp.QuoteMeta(key) + `[ \t]*=[ \t]*\[[^\]]*\]`)
}

// SetHarness enables or disables one harness in config.toml. The caller holds
// lockfile.Acquire.
func SetHarness(id string, enabled bool) error {
	return setListEntry("harnesses", func(c *Config) []string {
		if enabled && len(c.Harnesses) == 0 {
			return []string{"claude"} // implied, but clearer when written out
		}
		return c.Harnesses
	}, id, enabled)
}

// SetOpencodeEnv adds a variable name to opencode_env, or removes it. The
// caller holds lockfile.Acquire.
func SetOpencodeEnv(name string, listed bool) error {
	return setListEntry("opencode_env", func(c *Config) []string { return c.OpencodeEnv }, name, listed)
}

// setListEntry adds entry to, or removes it from, the top-level list named key.
//
// It edits only that assignment instead of using Save: users edit
// this file by hand, and Save would drop their comments and any key a newer
// ahjo wrote, and freeze today's defaults into it. Names this binary doesn't
// know stay in the list for the same reason.
func setListEntry(key string, current func(*Config) []string, entry string, present bool) error {
	c, err := Load() // also refuses a broken or newer-version file
	if err != nil {
		return err
	}
	names := slices.Clone(current(c))
	if slices.Contains(names, entry) == present {
		return nil
	}
	if present {
		names = append(names, entry)
	} else {
		names = slices.DeleteFunc(names, func(n string) bool { return n == entry })
	}

	b, err := os.ReadFile(paths.ConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		b = []byte(fmt.Sprintf("version = %d\n", Version))
	} else if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	out, err := replaceList(string(b), key, names)
	if err != nil {
		return err
	}
	return writeConfig([]byte(out))
}

// tomlString matches a one-line TOML string, basic or literal.
var tomlString = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'[^']*'`)

// replaceList returns body with its top-level list named key set to names. The
// result is parsed again and compared, so an unusual layout yields an error
// rather than a damaged file. So does a comment inside the list, which would
// otherwise be lost.
func replaceList(body, key string, names []string) (string, error) {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	line := key + " = [" + strings.Join(quoted, ", ") + "]"

	var out string
	manual := fmt.Errorf("could not update %s safely; set this line in it by hand: %s", paths.ConfigPath(), line)
	if loc := listAssignment(key).FindStringIndex(body); loc != nil {
		// A # inside a quoted name is not a comment.
		if strings.Contains(tomlString.ReplaceAllString(body[loc[0]:loc[1]], ""), "#") {
			return "", manual
		}
		out = body[:loc[0]] + line + body[loc[1]:]
	} else {
		// The first line is the one place that is never inside a [table].
		out = line + "\n" + body
	}

	var before, after map[string]any
	_, errBefore := toml.Decode(body, &before)
	_, errAfter := toml.Decode(out, &after)
	want := make([]any, len(names))
	for i, n := range names {
		want[i] = n
	}
	ok := errBefore == nil && errAfter == nil && reflect.DeepEqual(after[key], want)
	delete(before, key)
	delete(after, key)
	if !ok || !reflect.DeepEqual(before, after) {
		return "", manual
	}
	return out, nil
}

// ParseHarnesses validates a `--harnesses` value: a comma-separated list drawn
// from known, or "none" (returned as an empty list). It lives here because
// both the in-VM CLI and the Mac shim need it.
func ParseHarnesses(value string, known []string) ([]string, error) {
	if strings.TrimSpace(value) == "none" {
		return nil, nil
	}
	var ids []string
	for _, id := range strings.Split(value, ",") {
		id = strings.TrimSpace(id)
		if !slices.Contains(known, id) {
			return nil, fmt.Errorf("--harnesses: invalid value %q (use a comma-separated list of %s, or none)", id, strings.Join(known, ", "))
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
