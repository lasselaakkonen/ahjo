//go:build darwin

package main

import "testing"

func TestParseInitHarnesses(t *testing.T) {
	for _, c := range []struct {
		name    string
		args    []string
		want    string
		wantErr bool
	}{
		{"absent", []string{"-y"}, "", false},
		{"separate value", []string{"--harnesses", "codex", "-y"}, "codex", false},
		{"equals value", []string{"-y", "--harnesses=codex"}, "codex", false},
		{"normalised", []string{"--harnesses=claude, codex"}, "claude,codex", false},
		{"several", []string{"--harnesses", "codex,agy,opencode"}, "codex,agy,opencode", false},
		{"none", []string{"--harnesses", "none"}, "none", false},
		{"last wins", []string{"--harnesses=none", "--harnesses", "codex"}, "codex", false},
		{"missing value", []string{"--harnesses"}, "", true},
		{"empty value", []string{"--harnesses="}, "", true},
		{"flag as value", []string{"--harnesses", "-y"}, "", true},
		{"unknown", []string{"--harnesses=bogus"}, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseInitHarnesses(c.args)
			if got != c.want || (err != nil) != c.wantErr {
				t.Fatalf("got %q, %v; want %q, error %v", got, err, c.want, c.wantErr)
			}
		})
	}
}
