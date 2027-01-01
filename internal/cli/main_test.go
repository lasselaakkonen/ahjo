package cli

import (
	"os"
	"strings"
	"testing"
)

// TestMain drops the developer's own credentials, which ahjo itself exports in
// its containers: tests must neither depend on them nor print them on failure.
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasSuffix(name, "_KEY") || strings.HasSuffix(name, "_TOKEN") {
			_ = os.Unsetenv(name)
		}
	}
	os.Exit(m.Run())
}
