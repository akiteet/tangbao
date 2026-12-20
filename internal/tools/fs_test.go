package tools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadStreamingOffsetLimitAndUTF8Boundaries(t *testing.T) {
	root := t.TempDir()
	// Create a >1 MiB UTF-8 file with multi-byte emoji around a mid-file offset.
	prefix := strings.Repeat("a", 512*1024)
	mid := "😀中文边界"
	suffix := strings.Repeat("b", 512*1024)
	content := prefix + mid + suffix
	filePath := filepath.Join(root, "big.txt")
	if err := os.WriteFile(filePath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Offset lands inside the 4-byte emoji (byte +2 into prefix); reader must align backwards to rune start.
	offsetInsideEmoji := len(prefix) + 2
	reqBytes, _ := json.Marshal(map[string]any{"path": "big.txt", "offset": offsetInsideEmoji, "limit": 6})
	out, err := goToolRun(t, reg, "read", string(reqBytes))
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Output     string `json:"output"`
		TotalBytes int64  `json:"totalBytes"`
		NextOffset int64  `json:"nextOffset"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("invalid read JSON: %v (%s)", err, out)
	}
	if resp.TotalBytes != int64(len(content)) {
		t.Fatalf("totalBytes = %d, want %d", resp.TotalBytes, len(content))
	}
	if !strings.HasPrefix(resp.Output, "😀") {
		t.Fatalf("expected rune-aligned start at emoji, got %q", resp.Output)
	}
	if resp.NextOffset <= int64(len(prefix)) || resp.NextOffset >= int64(len(content)) {
		t.Fatalf("unexpected nextOffset %d", resp.NextOffset)
	}

	// Binary file must be rejected.
	if err := os.WriteFile(filepath.Join(root, "bin.dat"), []byte("hello\x00world"), 0o600); err != nil {
		t.Fatal(err)
	}
	binOut, err := goToolRun(t, reg, "read", `{"path":"bin.dat","offset":0,"limit":10}`)
	if err != nil || !strings.Contains(binOut, "not UTF-8 text") {
		t.Fatalf("expected UTF-8 error for binary file, got %q, %v", binOut, err)
	}

	// Offset beyond EOF must fail cleanly.
	oobOut, err := goToolRun(t, reg, "read", `{"path":"big.txt","offset":99999999,"limit":10}`)
	if err != nil || !strings.Contains(oobOut, "offset exceeds") {
		t.Fatalf("expected offset exceeds error, got %q, %v", oobOut, err)
	}
}

func TestGrepStreamingContextPaginationAndCaps(t *testing.T) {
	root := t.TempDir()
	// 1. Overlapping context lines should emit in order without duplicates.
	sample := "line1\nmatchA\nline3\nmatchB\nline5\nline6\n"
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := goToolRun(t, reg, "grep", `{"path":"sample.txt","pattern":"match","context":1}`)
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Lines      []string `json:"lines"`
		NextOffset int      `json:"nextOffset"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Lines) != 5 {
		t.Fatalf("expected 5 deduplicated lines with context=1, got %d: %#v", len(resp.Lines), resp.Lines)
	}

	// 2. Oversized single line (> maxGrepLineBytes) must not crash or fail with ErrTooLong.
	longLine := "needle-start " + strings.Repeat("x", maxGrepLineBytes+512) + "\nnormal needle-after\n"
	if err := os.WriteFile(filepath.Join(root, "longline.txt"), []byte(longLine), 0o600); err != nil {
		t.Fatal(err)
	}
	longOut, err := goToolRun(t, reg, "grep", `{"path":"longline.txt","pattern":"needle"}`)
	if err != nil {
		t.Fatal(err)
	}
	var longResp struct {
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal([]byte(longOut), &longResp); err != nil {
		t.Fatal(err)
	}
	if len(longResp.Lines) != 2 || !strings.Contains(longResp.Lines[1], ":2:normal needle-after") {
		t.Fatalf("expected bounded line grep to continue to line 2, got %#v", longResp.Lines)
	}

	// 3. Per-file byte cap stops scanning past maxGrepFileBytes without OOM.
	var bigBuf bytes.Buffer
	chunk := bytes.Repeat([]byte("filler line padding data\n"), 4096)
	for bigBuf.Len() < maxGrepFileBytes+1024 {
		bigBuf.Write(chunk)
	}
	bigBuf.WriteString("PAST_CAP_NEEDLE\n")
	if err := os.WriteFile(filepath.Join(root, "huge.log"), bigBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	hugeOut, err := goToolRun(t, reg, "grep", `{"path":"huge.log","pattern":"PAST_CAP_NEEDLE"}`)
	if err != nil {
		t.Fatal(err)
	}
	var hugeResp struct {
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal([]byte(hugeOut), &hugeResp); err != nil {
		t.Fatal(err)
	}
	if len(hugeResp.Lines) != 0 {
		t.Fatalf("expected per-file cap to stop before PAST_CAP_NEEDLE, got %#v", hugeResp.Lines)
	}

	// 4. Binary file is skipped cleanly.
	if err := os.WriteFile(filepath.Join(root, "bin.txt"), []byte("match\x00hidden\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binOut, err := goToolRun(t, reg, "grep", `{"path":"bin.txt","pattern":"match"}`)
	if err != nil {
		t.Fatal(err)
	}
	var binResp struct {
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal([]byte(binOut), &binResp); err != nil {
		t.Fatal(err)
	}
	if len(binResp.Lines) != 0 {
		t.Fatalf("expected binary file to be skipped, got %#v", binResp.Lines)
	}
}
