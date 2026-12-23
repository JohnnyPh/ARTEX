package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

func TestViewImageReturnsModelImageBlock(t *testing.T) {
	base := t.TempDir()
	runDir := filepath.Join(base, "tasks", "1", "i2")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "pixel.png"), png, 0o644); err != nil {
		t.Fatal(err)
	}
	var imageTool actool.CoreTool
	for _, tool := range defaultTools(base) {
		if tool.Name() == "view_image" {
			imageTool = tool
			break
		}
	}
	if imageTool == nil {
		t.Fatal("view_image missing from default tools")
	}
	res, err := imageTool.Call(context.Background(), json.RawMessage(`{"file_path":"pixel.png"}`), &actool.ToolContext{WorkingDir: runDir})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || len(res.Content) != 2 || res.Content[1].Type != llm.BlockImage || res.Content[1].Source == nil {
		t.Fatalf("result = %#v", res)
	}
	if res.Content[1].Source.MediaType != "image/png" || res.Content[1].Source.Data != base64.StdEncoding.EncodeToString(png) {
		t.Fatalf("image block = %#v", res.Content[1])
	}
}

func TestViewImageKeepsWorkspaceBoundary(t *testing.T) {
	base := t.TempDir()
	runDir := filepath.Join(base, "tasks", "1", "i2")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tool := &confinedFileTool{CoreTool: newViewImageTool(), base: base, run: runConfinedViewImage}
	res, err := tool.Call(context.Background(), json.RawMessage(`{"file_path":"../../secret.png"}`), &actool.ToolContext{WorkingDir: runDir})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || res.Content[0].Type != llm.BlockText {
		t.Fatalf("outside path result = %#v", res)
	}
}
