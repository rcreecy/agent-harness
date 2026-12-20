package mcp

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agent-harness/internal/store"
)

var directorFixtureClock = time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)

func TestDirectorDisplaySafetyV11(t *testing.T) {
	for _, tc := range []struct {
		objective    string
		want, forbid []string
	}{
		{"Update src/parser/reader.go for [ARM64] Windows/Linux CI/CD and secret management documentation", []string{"src/parser/reader.go", "[ARM64]", "Windows/Linux", "CI/CD", "secret management documentation"}, []string{"[content omitted]"}},
		{"Fix parser password=FAKE_VALUE_72 in C:\\Users\\Example\\private.txt", []string{"Fix parser", "password"}, []string{"FAKE_VALUE_72", "Users\\Example"}},
		{"Review parser\n# Approved\x1b[31m\u202e [open](javascript:example)", []string{"Review parser"}, []string{"\x1b", "\u202e", "javascript:example", "\n# Approved", "[open]("}},
		{"Inspect Authorization: Bearer FAKE_TOKEN_99 and www.example.test/path [C:\\Users\\Example\\secret.txt] and src/../private", []string{"Inspect", "authorization"}, []string{"FAKE_TOKEN_99", "www.example.test", "Users\\Example", "src/../private"}},
		{"Inspect ~/private/key and ../outside plus \\\\host\\share and /home/example/key", []string{"Inspect"}, []string{"~/private", "../outside", "host\\share", "/home/example"}},
	} {
		v := projectDirector(store.CoordinatorGrant{ProjectID: "p", MissionID: "m", Version: 1}, store.CoordinatorMissionAvailability{Objective: tc.objective}, nil, nil, nil, nil, directorFixtureClock)
		for _, out := range []string{v.Objective, v.Brief, v.Report, store.Marshal(v)} {
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing safe context %q", w)
				}
			}
			for _, w := range tc.forbid {
				if strings.Contains(out, w) {
					t.Errorf("unsafe display marker %q", w)
				}
			}
			if !utf8.ValidString(out) {
				t.Error("invalid UTF-8")
			}
		}
	}
}
