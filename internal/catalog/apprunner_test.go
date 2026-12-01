package catalog

import (
	"slices"
	"strings"
	"testing"
)

func TestAppRunnerTemplate(t *testing.T) {
	spec, err := AppRunnerTemplate("")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Name.String() != AppRunnerName || spec.Builder.String() != "arilbox-build-"+AppRunnerName || spec.From.String() != "debian/13" {
		t.Errorf("spec = %+v", spec)
	}
	var cmds []string
	for _, st := range spec.Steps {
		if len(st.Cmd) == 0 || st.Label == "" {
			t.Fatalf("empty step %+v", st)
		}
		cmds = append(cmds, strings.Join(st.Cmd, " "))
		// No shells: every step is a plain argv.
		if slices.Contains([]string{"sh", "bash", "/bin/sh"}, st.Cmd[0]) {
			t.Errorf("shell step %v", st.Cmd)
		}
	}
	all := strings.Join(cmds, "\n")
	for _, want := range []string{"install podman", "nvidia-container-toolkit-base", "systemctl enable arilbox-cdi.service", "truncate -s 0 /etc/machine-id"} {
		if !strings.Contains(all, want) {
			t.Errorf("no step with %q:\n%s", want, all)
		}
	}
}
