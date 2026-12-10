package nativecontrol

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestVerificationFencesPossiblySubmittedCommandWithoutTerminalResult(t *testing.T) {
	replies := strings.Join([]string{
		`{"id":1,"result":{"userAgent":"fixture","codexHome":"home"}}`,
		`{"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}`,
		`{"id":3,"result":{"config":{"windows":{"sandbox":"mxc"}}}}`,
		`{"id":4,"result":{"status":"ready"}}`,
	}, "\n") + "\n"
	const terminal = `{"id":5,"result":{"exitCode":0}}` + "\n"
	for _, test := range []struct {
		name, reply string
		submit      func(func() error) error
		uncertain   bool
		sent        bool
	}{
		{"lost confirmation", "", func(fn func() error) error { return fn() }, true, true},
		{"send fence failed after effect", terminal, func(fn func() error) error { return errors.Join(fn(), fmt.Errorf("fixture release failure")) }, true, true},
		{"stale before send", terminal, func(func() error) error { return fmt.Errorf("fixture stale grant") }, false, false},
		{"confirmed exit", terminal, func(fn func() error) error { return fn() }, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var writes bytes.Buffer
			client := newRPCClient(strings.NewReader(replies+test.reply), &writes)
			_, err := verifyReadOnlyCommand(client, "home", "cwd", "snapshot", []string{"fixture"}, time.Second, test.submit)
			if errors.Is(err, ErrVerificationStillUncertain) != test.uncertain || strings.Contains(writes.String(), "command/exec") != test.sent {
				t.Fatalf("unexpected send certainty: %v, %s", err, writes.String())
			}
		})
	}
}
