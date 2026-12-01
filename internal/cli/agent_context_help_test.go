package cli

import (
	"bytes"
	"strings"
	"testing"
)

// GL-193: the agent-context commands are no longer experimental, and no
// help of theirs says they are.
func TestAgentContextHelpHasNoExperimentalLabel(t *testing.T) {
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
		if help := out.String() + errOut.String(); strings.Contains(strings.ToLower(help), "experimental") {
			t.Errorf("%s --help still says it is experimental:\n%s", strings.Join(path, " "), help)
		}
	}
}
