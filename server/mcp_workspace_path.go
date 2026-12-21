package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/Autumn-27/artex/agent"
	actool "github.com/Autumn-27/norma/tool"
)

// mcpWorkspacePathTool makes the task-local /workspace path shown to an agent
// usable by MCP servers that run in the panel or in a separate container. The
// remote container mounts the panel's task root at the same absolute path.
// Only existing paths inside the calling task are translated; symlink escapes,
// another task's path, and non-existent output paths fail closed.
type mcpWorkspacePathTool struct{ actool.CoreTool }

// wrapMCPWorkspacePathTool leaves task-scoped stdio MCP tools alone because
// their container already shares the worker's /workspace mount. Other MCP
// transports need the panel-side task path used by mcpWorkspacePathTool.
func wrapMCPWorkspacePathTool(tool actool.CoreTool, taskScoped bool) actool.CoreTool {
	if taskScoped {
		return tool
	}
	return &mcpWorkspacePathTool{CoreTool: tool}
}

func (t *mcpWorkspacePathTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	info, ok := agent.SandboxRunInfoFromContext(ctx)
	if !ok || strings.TrimSpace(info.TaskDir) == "" || !json.Valid(in) {
		return t.CoreTool.Call(ctx, in, tc)
	}
	var value any
	if err := json.Unmarshal(in, &value); err != nil {
		return t.CoreTool.Call(ctx, in, tc)
	}
	rewritten, changed, err := rewriteMCPWorkspaceValue(value, info.TaskDir)
	if err != nil {
		return actool.Errorf("task workspace path refused: " + err.Error()), nil
	}
	if !changed {
		return t.CoreTool.Call(ctx, in, tc)
	}
	raw, err := json.Marshal(rewritten)
	if err != nil {
		return actool.Errorf("task workspace path rewrite failed: " + err.Error()), nil
	}
	return t.CoreTool.Call(ctx, raw, tc)
}

func rewriteMCPWorkspaceValue(value any, taskDir string) (any, bool, error) {
	switch x := value.(type) {
	case string:
		rewritten, changed, err := rewriteMCPWorkspacePath(x, taskDir)
		return rewritten, changed, err
	case []any:
		out := make([]any, len(x))
		changed := false
		for i, item := range x {
			next, itemChanged, err := rewriteMCPWorkspaceValue(item, taskDir)
			if err != nil {
				return nil, false, err
			}
			out[i] = next
			changed = changed || itemChanged
		}
		if !changed {
			return value, false, nil
		}
		return out, true, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		changed := false
		for key, item := range x {
			next, itemChanged, err := rewriteMCPWorkspaceValue(item, taskDir)
			if err != nil {
				return nil, false, fmt.Errorf("%s: %w", key, err)
			}
			out[key] = next
			changed = changed || itemChanged
		}
		if !changed {
			return value, false, nil
		}
		return out, true, nil
	default:
		return value, false, nil
	}
}

func rewriteMCPWorkspacePath(input, taskDir string) (string, bool, error) {
	requested := input
	workspacePath := input == "/workspace" || strings.HasPrefix(input, "/workspace/")
	if workspacePath {
		clean := path.Clean(input)
		if clean != "/workspace" && !strings.HasPrefix(clean, "/workspace/") {
			return "", false, fmt.Errorf("%q escapes /workspace", input)
		}
		rel := strings.TrimPrefix(clean, "/workspace")
		rel = strings.TrimPrefix(rel, "/")
		requested = filepath.Join(taskDir, filepath.FromSlash(rel))
	}

	cleanTask := filepath.Clean(taskDir)
	tasksRoot := filepath.Dir(cleanTask)
	cleanRequested := filepath.Clean(requested)
	underTasks, err := pathWithin(cleanRequested, tasksRoot)
	if err != nil || !underTasks {
		return input, false, nil
	}
	underTask, err := pathWithin(cleanRequested, cleanTask)
	if err != nil || !underTask {
		return "", false, fmt.Errorf("%q is outside the current task", input)
	}

	resolvedRoot, err := filepath.EvalSymlinks(cleanTask)
	if err != nil {
		return "", false, fmt.Errorf("resolve current task root: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(cleanRequested)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, fmt.Errorf("%q does not exist; MCP input files must already exist (use the MCP's own output directory for generated files)", input)
		}
		return "", false, fmt.Errorf("resolve %q: %w", input, err)
	}
	inside, err := pathWithin(resolved, resolvedRoot)
	if err != nil || !inside {
		return "", false, fmt.Errorf("%q resolves outside the current task", input)
	}
	return resolved, resolved != input, nil
}

func pathWithin(candidate, root string) (bool, error) {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false, err
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))), nil
}
