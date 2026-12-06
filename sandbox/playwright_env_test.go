package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkerBrowserEnvironmentStaysOnTaskProxy(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("docker.go"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{
		`"PLAYWRIGHT_MCP_PROXY_SERVER=" + proxyURL`,
		`"PLAYWRIGHT_MCP_SANDBOX=false"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("worker browser environment missing %s", want)
		}
	}
	if strings.Contains(s, "PLAYWRIGHT_MCP_PROXY_BYPASS") {
		t.Fatal("worker browser must not receive a proxy bypass")
	}
}
