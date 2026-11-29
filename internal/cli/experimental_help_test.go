package cli

import (
	"bytes"
	"strings"
	"testing"
)

// GL-192: 1.1.0 ships the agent-context commands as experimental, and each
// one's own help says so.
func TestAgentContextCommandsSayExperimentalInHelp(t *testing.T) {
	for _, path := range [][]string{
		{"role"}, {"role", "set"}, {"role", "clear"}, {"role", "list"},
		{"sync"}, {"run"}, {"context"},
	} {
		var out, errOut bytes.Buffer
		root := New(&out, &errOut)
		root.SetArgs(append(append([]string{}, path...), "--help"))
		if err := root.Execute(); err != nil {
			t.Fatalf("%s --help: %v\n%s", strings.Join(path, " "), err, errOut.String())
		}
		if help := out.String() + errOut.String(); !strings.Contains(help, "(experimental)") {
			t.Errorf("%s --help doesn't say it is experimental:\n%s", strings.Join(path, " "), help)
		}
	}
}
