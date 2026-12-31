package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/lasselaakkonen/ahjo/internal/initflow"
)

// The step must run in both `ahjo init` and `ahjo update`, the latter so
// existing installs pick it up.
func TestLimaDNSStepWiring(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	title := limaDNSStep().Title

	var initTitles []string
	for _, s := range vmInitSteps(context.Background(), vmInitOptions{yes: true}) {
		initTitles = append(initTitles, s.Title)
	}
	if stepIndex(initTitles, title) < 0 {
		t.Errorf("init steps lack %q: %q", title, initTitles)
	}

	var updTitles []string
	for _, s := range vmUpdateSteps(context.Background()) {
		updTitles = append(updTitles, s.Title)
	}
	if stepIndex(updTitles, title) < 0 {
		t.Errorf("update steps lack %q: %q", title, updTitles)
	}
}

func TestLimaDNSStepShow(t *testing.T) {
	s := limaDNSStep()
	for _, want := range []string{initflow.LimaDNSDropInPath, "DNS=", "UseDNS=false", "networkctl reload"} {
		if !strings.Contains(s.Show, want) {
			t.Errorf("Show lacks %q:\n%s", want, s.Show)
		}
	}
}
