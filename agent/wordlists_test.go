package agent

import (
	"strings"
	"testing"
)

func TestBundledWordlistPathIsCodeOwned(t *testing.T) {
	for name, prompt := range map[string]string{
		"worker":  workerSystem("", "", "/data", "/run"),
		"planner": plannerSystem("goal", "/data", "/run"),
	} {
		if !strings.Contains(prompt, "/opt/wordlists/api.txt") {
			t.Errorf("%s prompt lacks the runtime wordlist path", name)
		}
		if strings.Contains(prompt, "/app/skills/api-recon/wordlists/api.txt") {
			t.Errorf("%s prompt still names the panel-only wordlist path", name)
		}
	}
}
