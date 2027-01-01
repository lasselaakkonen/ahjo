package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lasselaakkonen/ahjo/internal/paths"
)

func TestSetHarness(t *testing.T) {
	cases := []struct {
		name    string
		body    string // "" = no file
		id      string
		enabled bool
		want    string
	}{
		{"no file", "", "codex", true, "harnesses = [\"claude\", \"codex\"]\nversion = 1\n"},
		{
			"key absent: rest of the file untouched",
			"# my notes\nversion = 1\nfuture_key = [\"X\"]\n\n[network]\nallow_cidrs = [\"10.1.0.0/16\"] # office\n",
			"codex", true,
			"harnesses = [\"claude\", \"codex\"]\n# my notes\nversion = 1\nfuture_key = [\"X\"]\n\n[network]\nallow_cidrs = [\"10.1.0.0/16\"] # office\n",
		},
		{
			"unknown names kept on enable",
			"version = 1\nharnesses = [\n  \"claude\",\n  \"newer\",\n] # agents\n",
			"codex", true,
			"version = 1\nharnesses = [\"claude\", \"newer\", \"codex\"] # agents\n",
		},
		{
			"unknown names kept on disable",
			"version = 1\nharnesses = [\"claude\", \"codex\", \"newer\"]\n",
			"codex", false,
			"version = 1\nharnesses = [\"claude\", \"newer\"]\n",
		},
		{
			"# inside a name is not a comment",
			"harnesses = [\"claude\", \"a#b\", 'c#d']\n",
			"codex", true,
			"harnesses = [\"claude\", \"a#b\", \"c#d\", \"codex\"]\n",
		},
		{"already enabled", "harnesses=['codex']\n", "codex", true, "harnesses=['codex']\n"},
		{"already disabled", "version = 1\n", "codex", false, "version = 1\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			if c.body != "" {
				writeTestConfig(t, c.body)
			}
			if err := SetHarness(c.id, c.enabled); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(paths.ConfigPath())
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != c.want {
				t.Fatalf("got:\n%s\nwant:\n%s", b, c.want)
			}
		})
	}
}

// A file ahjo can't edit with certainty must be left exactly as it was.
func TestSetHarnessLeavesUneditableFileAlone(t *testing.T) {
	for name, body := range map[string]string{
		"comment in list": "harnesses = [\n  \"claude\", # it's required\n  \"newer\",\n]\n",
		"quoted key":      "\"harnesses\" = [\"claude\"]\n",
		"broken TOML":     "version = \n",
		"newer version":   "version = 99\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			writeTestConfig(t, body)
			if err := SetHarness("codex", true); err == nil {
				t.Fatal("want an error")
			}
			if b, _ := os.ReadFile(paths.ConfigPath()); string(b) != body {
				t.Fatalf("file changed:\n%s", b)
			}
		})
	}
}

func TestSetOpencodeEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const before = "# mine\nversion = 1\nharnesses = [\"claude\", \"opencode\"] # agents\n"
	writeTestConfig(t, before)
	set := func(name string, listed bool, want string) {
		t.Helper()
		if err := SetOpencodeEnv(name, listed); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(paths.ConfigPath()); string(b) != want {
			t.Fatalf("got:\n%s\nwant:\n%s", b, want)
		}
	}
	set("A_KEY", false, before)
	set("A_KEY", true, "opencode_env = [\"A_KEY\"]\n"+before)
	set("B_KEY", true, "opencode_env = [\"A_KEY\", \"B_KEY\"]\n"+before)
	set("A_KEY", false, "opencode_env = [\"B_KEY\"]\n"+before)
	set("B_KEY", false, "opencode_env = []\n"+before)

	const commented = "opencode_env = [\n  \"A_KEY\", # work\n]\n"
	writeTestConfig(t, commented)
	if err := SetOpencodeEnv("B_KEY", true); err == nil || !strings.Contains(err.Error(), `opencode_env = ["A_KEY", "B_KEY"]`) {
		t.Errorf("err = %v, want one with the line to set", err)
	}
	if b, _ := os.ReadFile(paths.ConfigPath()); string(b) != commented {
		t.Errorf("file changed:\n%s", b)
	}
}

func writeTestConfig(t *testing.T, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(paths.ConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ConfigPath(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestParseHarnesses(t *testing.T) {
	known := []string{"claude", "codex"}
	for value, want := range map[string][]string{
		"none":                   nil,
		"codex":                  {"codex"},
		" claude , codex, codex": {"claude", "codex"},
	} {
		got, err := ParseHarnesses(value, known)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseHarnesses(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"", "bogus", "codex,", "none,codex", "-y", "Codex"} {
		if _, err := ParseHarnesses(value, known); err == nil || !strings.Contains(err.Error(), "claude, codex") {
			t.Errorf("ParseHarnesses(%q) error = %v, want one listing the valid names", value, err)
		}
	}
}
