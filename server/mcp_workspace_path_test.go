package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	actool "github.com/Autumn-27/norma/tool"
)

func TestMCPWorkspacePathToolRewritesNestedTaskPaths(t *testing.T) {
	root := t.TempDir()
	taskDir := filepath.Join(root, "31")
	file := filepath.Join(taskDir, "i2090", "app.bin")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolvedFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	inner := actool.Build(actool.Spec{
		Name: "mcp__REA__open_binary",
		Run: func(_ context.Context, raw json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			return actool.Text("ok"), nil
		},
	})
	tool := &mcpWorkspacePathTool{CoreTool: inner}
	ctx := agent.WithSandboxRunInfo(context.Background(), agent.SandboxRunInfo{TaskID: "31", TaskDir: taskDir})
	res, err := tool.Call(ctx, json.RawMessage(`{"path":"/workspace/i2090/app.bin","files":["/workspace/i2090/app.bin"],"note":"see /workspace/i2090/app.bin"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("Call: result=%+v err=%v", res, err)
	}
	if got["path"] != resolvedFile {
		t.Fatalf("path=%q, want %q", got["path"], resolvedFile)
	}
	files, _ := got["files"].([]any)
	if len(files) != 1 || files[0] != resolvedFile {
		t.Fatalf("files=%v, want [%q]", files, resolvedFile)
	}
	if got["note"] != "see /workspace/i2090/app.bin" {
		t.Fatalf("ordinary prose was rewritten: %q", got["note"])
	}
}

func TestMCPWorkspacePathToolLeavesTaskScopedContainerPathsAlone(t *testing.T) {
	inner := actool.Build(actool.Spec{Name: "mcp__rea__open_binary"})
	if got := wrapMCPWorkspacePathTool(inner, true); got != inner {
		t.Fatal("task-scoped stdio MCP was wrapped with panel path translation")
	}
	if _, ok := wrapMCPWorkspacePathTool(inner, false).(*mcpWorkspacePathTool); !ok {
		t.Fatal("panel or remote MCP did not receive workspace path translation")
	}
}

func TestMCPWorkspacePathToolRejectsEscapesAndMissingPaths(t *testing.T) {
	root := t.TempDir()
	taskDir := filepath.Join(root, "31")
	other := filepath.Join(root, "32")
	if err := os.MkdirAll(filepath.Join(taskDir, "i2090"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(taskDir, "i2090", "escape")); err != nil {
		t.Fatal(err)
	}
	called := false
	inner := actool.Build(actool.Spec{
		Name: "mcp__REA__open_binary",
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			called = true
			return actool.Text("unexpected"), nil
		},
	})
	tool := &mcpWorkspacePathTool{CoreTool: inner}
	ctx := agent.WithSandboxRunInfo(context.Background(), agent.SandboxRunInfo{TaskID: "31", TaskDir: taskDir})
	for _, input := range []string{
		`{"path":"/workspace/../32/secret"}`,
		`{"path":"/workspace/i2090/escape/secret"}`,
		`{"path":"/workspace/i2090/missing.bin"}`,
		`{"path":"` + filepath.ToSlash(filepath.Join(other, "secret")) + `"}`,
	} {
		res, err := tool.Call(ctx, json.RawMessage(input), nil)
		if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "refused") {
			t.Fatalf("input=%s result=%+v err=%v", input, res, err)
		}
	}
	if called {
		t.Fatal("underlying MCP tool was called for a refused path")
	}
}
