package tools

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type deleteTool struct{ goToolRoot }

func (deleteTool) Name() string { return "delete" }
func (deleteTool) Description() string {
	return "Delete a project file or directory; recursive deletes directory contents. Requires approval."
}
func (deleteTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"recursive":{"type":"boolean"}},"required":["path"]}`)
}
func (t deleteTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	path, err := t.confinedPath(req.Path)
	if err != nil {
		return "", err
	}
	if t.isWorkspaceRoot(path) {
		return "", errors.New("cannot delete a workspace root")
	}
	if msg, ok, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "delete", Path: req.Path, Recursive: req.Recursive})); !ok {
		return msg, err
	}
	release, err := t.workspace.Writes.acquire(ctx, t.root)
	if err != nil {
		return "", err
	}
	defer release()
	if path, err = t.confinedPath(req.Path); err != nil {
		return "", err
	}
	if t.isWorkspaceRoot(path) {
		return "", errors.New("cannot delete a workspace root")
	}
	if req.Recursive {
		err = os.RemoveAll(path)
	} else {
		err = os.Remove(path)
	}
	if err != nil {
		return "", err
	}
	return "deleted " + req.Path, nil
}

type moveTool struct{ goToolRoot }

func (moveTool) Name() string { return "move" }
func (moveTool) Description() string {
	return "Move a project file or directory to another project path. Requires approval."
}
func (moveTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"from":{"type":"string"},"to":{"type":"string"}},"required":["from","to"]}`)
}
func (t moveTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	from, err := t.confinedPath(req.From)
	if err != nil {
		return "", err
	}
	to, err := t.confinedPath(req.To)
	if err != nil {
		return "", err
	}
	if t.isWorkspaceRoot(from) || t.isWorkspaceRoot(to) {
		return "", errors.New("cannot move a workspace root")
	}
	if msg, ok, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "move", Path: req.From, Command: req.To, Destination: req.To})); !ok {
		return msg, err
	}
	release, err := t.workspace.Writes.acquire(ctx, t.root)
	if err != nil {
		return "", err
	}
	defer release()
	if from, err = t.confinedPath(req.From); err != nil {
		return "", err
	}
	if to, err = t.confinedPath(req.To); err != nil {
		return "", err
	}
	if t.isWorkspaceRoot(from) || t.isWorkspaceRoot(to) {
		return "", errors.New("cannot move a workspace root")
	}
	if err := os.Rename(from, to); err != nil {
		return "", err
	}
	return fmt.Sprintf("moved %s to %s", req.From, req.To), nil
}

// readTool reads a UTF-8 text file from the project.
type readTool struct{ goToolRoot }

func (readTool) Name() string { return "read" }
func (readTool) Description() string {
	return "Read a file. Optional offset and limit select bytes; use nextOffset to continue."
}
func (readTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":262144}},"required":["path"]}`)
}
func (t readTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Path   string `json:"path"`
		Offset *int64 `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	path, err := t.readPath(req.Path)
	if err != nil {
		return "", err
	}
	if ToolState(ctx) != nil {
		if msg, allowed, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "read", Path: req.Path})); !allowed {
			return msg, err
		}
	}
	if req.Offset == nil && req.Limit == 0 {
		return t.files.ReadFileText(path)
	}
	offset := int64(0)
	if req.Offset != nil {
		offset = *req.Offset
	}
	if offset < 0 || req.Limit < 0 || req.Limit > 262144 {
		return "", errors.New("invalid offset or limit")
	}
	limit := req.Limit
	if limit == 0 {
		limit = 65536
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("path is a directory")
	}
	size := info.Size()
	if offset > size {
		return "", errors.New("offset exceeds file length")
	}
	if offset > 0 {
		if err := validateUTF8Prefix(f, 8192); err != nil {
			return "", err
		}
	}
	back := min(offset, int64(utf8.UTFMax-1))
	probeStart := offset - back
	if _, err := f.Seek(probeStart, io.SeekStart); err != nil {
		return "", err
	}
	want := back + int64(limit) + int64(utf8.UTFMax)
	if remaining := size - probeStart; want > remaining {
		want = remaining
	}
	buf := make([]byte, want)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	buf = buf[:n]
	relStart := int(offset - probeStart)
	for relStart > 0 && relStart < len(buf) && !utf8.RuneStart(buf[relStart]) {
		relStart--
	}
	relEnd := relStart + limit
	if relEnd > len(buf) {
		relEnd = len(buf)
	}
	for relEnd < len(buf) && !utf8.RuneStart(buf[relEnd]) {
		relEnd++
	}
	chunk := buf[relStart:relEnd]
	if !utf8.Valid(chunk) || bytes.IndexByte(chunk, 0) >= 0 {
		return "", errors.New("file is not UTF-8 text")
	}
	result := map[string]any{"path": path, "output": string(chunk), "totalBytes": size}
	nextOffset := probeStart + int64(relEnd)
	if nextOffset < size {
		result["nextOffset"] = nextOffset
	}
	b, err := json.Marshal(result)
	return string(b), err
}

func validateUTF8Prefix(f *os.File, maxBytes int64) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	head := make([]byte, maxBytes)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	head = head[:n]
	if bytes.IndexByte(head, 0) >= 0 {
		return errors.New("file is not UTF-8 text")
	}
	trim := len(head)
	if n == int(maxBytes) && len(head) > 0 {
		start := max(0, len(head)-utf8.UTFMax)
		lastRune := -1
		for i := len(head) - 1; i >= start; i-- {
			if utf8.RuneStart(head[i]) {
				lastRune = i
				break
			}
		}
		if lastRune >= 0 && !utf8.FullRune(head[lastRune:]) {
			trim = lastRune
		}
	}
	if !utf8.Valid(head[:trim]) {
		return errors.New("file is not UTF-8 text")
	}
	return nil
}

// writeTool writes UTF-8 text to a project file, creating parent directories.
type writeTool struct{ goToolRoot }

func (t writeTool) LedgerFile(input json.RawMessage) (string, string) {
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Append  bool   `json:"append"`
	}
	if json.Unmarshal(input, &req) != nil {
		return "", ""
	}
	path, err := t.confinedPath(req.Path)
	if err != nil {
		return "", ""
	}
	if req.Append {
		return path, ""
	}
	sum := sha256.Sum256([]byte(req.Content))
	return path, hex.EncodeToString(sum[:])
}

func (writeTool) Name() string { return "write" }
func (writeTool) Description() string {
	return "Write UTF-8 text to a project file, creating parent directories. Pass append: true to append chunks when writing large files. Requires approval."
}
func (writeTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"append":{"type":"boolean"}},"required":["path","content"]}`)
}
func (t writeTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Append  bool   `json:"append"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	path, err := t.confinedPath(req.Path)
	if err != nil {
		return "", err
	}
	if msg, ok, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "write", Path: req.Path})); !ok {
		return msg, err
	}
	if req.Append {
		if err := t.mutateFile(ctx, path, func() error {
			var existing []byte
			data, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err == nil {
				if !utf8.Valid(data) {
					return errors.New("file is not UTF-8 text")
				}
				existing = data
			}
			return t.files.WriteFileText(path, string(existing)+req.Content)
		}); err != nil {
			return "", err
		}
		return fmt.Sprintf("appended %d bytes to %s", len(req.Content), req.Path), nil
	}
	if current, err := os.ReadFile(path); err == nil && sha256.Sum256(current) == sha256.Sum256([]byte(req.Content)) {
		return fmt.Sprintf("content already matches %s", req.Path), nil
	}
	if err := t.mutateFile(ctx, path, func() error { return t.files.WriteFileText(path, req.Content) }); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(req.Content), req.Path), nil
}

// editTool replaces the first occurrence of oldText with newText in a file.
type editTool struct{ goToolRoot }

func (editTool) Name() string { return "edit" }
func (editTool) Description() string {
	return "Replace the first occurrence of oldText with newText in a project file. Requires approval."
}
func (editTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"oldText":{"type":"string"},"newText":{"type":"string"}},"required":["path","oldText","newText"]}`)
}
func (t editTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Path    string `json:"path"`
		OldText string `json:"oldText"`
		NewText string `json:"newText"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	path, err := t.confinedPath(req.Path)
	if err != nil {
		return "", err
	}
	if msg, ok, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "edit", Path: req.Path})); !ok {
		return msg, err
	}
	if err := t.mutateFile(ctx, path, func() error { return t.files.EditFileText(path, req.OldText, req.NewText) }); err != nil {
		return "", err
	}
	return fmt.Sprintf("edited %s", req.Path), nil
}

// listTool lists the immediate children of a project directory (the root when
// path is omitted).
type listTool struct{ goToolRoot }

func (listTool) Name() string { return "list" }
func (listTool) Description() string {
	return "List a project directory's entries (name, type, size, mtime). path defaults to the project root."
}
func (listTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)
}
func (t listTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	dir := req.Path
	if strings.TrimSpace(dir) == "" {
		dir = t.root
	}
	path, err := t.confinedPath(dir)
	if err != nil {
		return "", err
	}
	if ToolState(ctx) != nil {
		if msg, allowed, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "list", Path: dir})); !allowed {
			return msg, err
		}
	}
	entries, err := t.files.ListDir(path)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// matchSearchGlob supports ** as a complete path component, including zero directories.
func matchSearchGlob(pattern, name string) (bool, error) {
	p := strings.Split(filepath.ToSlash(pattern), "/")
	n := strings.Split(filepath.ToSlash(name), "/")
	var match func(int, int) (bool, error)
	match = func(i, j int) (bool, error) {
		if i == len(p) {
			return j == len(n), nil
		}
		if p[i] == "**" {
			for k := j; k <= len(n); k++ {
				if ok, err := match(i+1, k); ok || err != nil {
					return ok, err
				}
			}
			return false, nil
		}
		if j == len(n) {
			return false, nil
		}
		ok, err := filepath.Match(p[i], n[j])
		if err != nil || !ok {
			return false, err
		}
		return match(i+1, j+1)
	}
	return match(0, 0)
}

func validateSearchGlob(pattern string) error {
	for _, part := range strings.Split(filepath.ToSlash(pattern), "/") {
		if part != "**" {
			if _, err := filepath.Match(part, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

func searchWalk(ctx context.Context, root string, visit func(string, fs.DirEntry) error) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() && path != root && (entry.Name() == ".git" || entry.Name() == "node_modules" || entry.Name() == "dist") {
			return filepath.SkipDir
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		return visit(path, entry)
	})
}

type grepTool struct{ goToolRoot }

func (grepTool) Name() string { return "grep" }
func (grepTool) Description() string {
	return "Search text using a Go regular expression. Returns pages of up to 500 lines; pass nextOffset as offset to continue."
}
func (grepTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"pattern":{"type":"string"},"include":{"type":"string"},"context":{"type":"integer","minimum":0},"offset":{"type":"integer","minimum":0}},"required":["pattern"]}`)
}
func (t grepTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Path    string `json:"path"`
		Pattern string `json:"pattern"`
		Include string `json:"include"`
		Context int    `json:"context"`
		Offset  int    `json:"offset"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	if req.Pattern == "" || req.Context < 0 || req.Offset < 0 {
		return "", errors.New("pattern required and context and offset must be nonnegative")
	}
	re, err := regexp.Compile(req.Pattern)
	if err != nil {
		return "", err
	}
	if err := validateSearchGlob(req.Include); err != nil {
		return "", err
	}
	path := req.Path
	if path == "" {
		path = "."
	}
	root, err := t.confinedPath(path)
	if err != nil {
		return "", err
	}
	if ToolState(ctx) != nil {
		if msg, allowed, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "grep", Path: path, Command: req.Pattern})); !allowed {
			return msg, err
		}
	}
	output := make([]string, 0, 501)
	seen := 0
	err = searchWalk(ctx, root, func(path string, entry fs.DirEntry) error {
		if len(output) > 500 {
			return fs.SkipAll
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			rel = entry.Name()
		}
		if req.Include != "" {
			name := filepath.ToSlash(rel)
			if !strings.Contains(req.Include, "/") {
				name = entry.Name()
			}
			ok, err := matchSearchGlob(req.Include, name)
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
		}
		return grepFile(ctx, path, re, req.Context, req.Offset, &seen, &output)
	})
	if err != nil {
		return "", err
	}
	result := map[string]any{}
	if len(output) > 500 {
		output = output[:500]
		result["nextOffset"] = req.Offset + 500
	}
	result["lines"] = output
	b, err := json.Marshal(result)
	return string(b), err
}

const (
	maxGrepFileBytes    = 32 << 20 // 32 MiB per-file streaming cap
	maxGrepLineBytes    = 1 << 20  // 1 MiB per-line buffer cap
	maxGrepContextLines = 500
)

func grepFile(ctx context.Context, path string, re *regexp.Regexp, contextLines, offset int, seen *int, output *[]string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	if contextLines > maxGrepContextLines {
		contextLines = maxGrepContextLines
	}

	slashPath := filepath.ToSlash(path)
	reader := bufio.NewReaderSize(file, 32*1024)

	type numberedLine struct {
		num  int
		text string
	}
	var prevRing []numberedLine
	if contextLines > 0 {
		prevRing = make([]numberedLine, 0, contextLines)
	}
	lastEmitted := 0
	afterRemaining := 0
	lineNo := 0
	bytesRead := 0

	emitLine := func(num int, text string) bool {
		if num <= lastEmitted {
			return true
		}
		lastEmitted = num
		if *seen >= offset {
			*output = append(*output, fmt.Sprintf("%s:%d:%s", slashPath, num, text))
		}
		*seen++
		return len(*output) <= 500
	}

	var lineBuf []byte
	for bytesRead < maxGrepFileBytes {
		if err := ctx.Err(); err != nil {
			return err
		}
		lineBytes, hasBinary, eof, readErr := readBoundedGrepLine(reader, lineBuf[:0], maxGrepLineBytes, maxGrepFileBytes, &bytesRead)
		if readErr != nil {
			return readErr
		}
		if hasBinary {
			return nil
		}
		if len(lineBytes) == 0 && eof {
			break
		}
		if cap(lineBytes) <= 64*1024 {
			lineBuf = lineBytes
		} else {
			lineBuf = nil
		}
		trimmed := bytes.TrimSuffix(bytes.TrimSuffix(lineBytes, []byte{'\n'}), []byte{'\r'})
		lineNo++
		line := string(trimmed)

		if re.MatchString(line) {
			for _, prev := range prevRing {
				if !emitLine(prev.num, prev.text) {
					return fs.SkipAll
				}
			}
			prevRing = prevRing[:0]
			if !emitLine(lineNo, line) {
				return fs.SkipAll
			}
			afterRemaining = contextLines
		} else if afterRemaining > 0 {
			if !emitLine(lineNo, line) {
				return fs.SkipAll
			}
			afterRemaining--
		} else if contextLines > 0 {
			if len(prevRing) == contextLines {
				copy(prevRing, prevRing[1:])
				prevRing[len(prevRing)-1] = numberedLine{num: lineNo, text: line}
			} else {
				prevRing = append(prevRing, numberedLine{num: lineNo, text: line})
			}
		}

		if eof {
			break
		}
	}
	return nil
}

func readBoundedGrepLine(reader *bufio.Reader, buf []byte, maxLine, maxFileBytes int, bytesRead *int) ([]byte, bool, bool, error) {
	truncated := false
	for {
		frag, err := reader.ReadSlice('\n')
		*bytesRead += len(frag)
		if bytes.IndexByte(frag, 0) >= 0 {
			return nil, true, false, nil
		}
		if !truncated {
			space := maxLine - len(buf)
			if space > 0 {
				take := frag
				if len(take) > space {
					take = take[:space]
					truncated = true
				}
				buf = append(buf, take...)
			} else {
				truncated = true
			}
		}
		if err == nil {
			return buf, false, false, nil
		}
		if errors.Is(err, io.EOF) {
			return buf, false, true, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if *bytesRead >= maxFileBytes {
				return buf, false, true, nil
			}
			continue
		}
		return nil, false, false, err
	}
}

type globTool struct{ goToolRoot }

func (globTool) Name() string { return "glob" }
func (globTool) Description() string {
	return "Find project files matching a glob, newest first. Returns pages of up to 1000 paths; pass nextOffset as offset to continue."
}
func (globTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"},"offset":{"type":"integer","minimum":0}},"required":["pattern"]}`)
}
func (t globTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Pattern string `json:"pattern"`
		Offset  int    `json:"offset"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	if req.Pattern == "" || filepath.IsAbs(req.Pattern) || req.Offset < 0 {
		return "", errors.New("relative pattern required and offset must be nonnegative")
	}
	if err := validateSearchGlob(req.Pattern); err != nil {
		return "", err
	}
	if ToolState(ctx) != nil {
		if msg, allowed, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "glob", Path: req.Pattern})); !allowed {
			return msg, err
		}
	}
	type fileHit struct {
		path  string
		mtime time.Time
	}
	var results []fileHit
	err := searchWalk(ctx, t.root, func(path string, entry fs.DirEntry) error {
		rel, err := filepath.Rel(t.root, path)
		if err != nil {
			return err
		}
		ok, err := matchSearchGlob(req.Pattern, filepath.ToSlash(rel))
		if err != nil || !ok {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		results = append(results, fileHit{filepath.ToSlash(rel), info.ModTime()})
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].mtime.Equal(results[j].mtime) {
			return results[i].path < results[j].path
		}
		return results[i].mtime.After(results[j].mtime)
	})
	start := req.Offset
	if start > len(results) {
		start = len(results)
	}
	end := start + 1000
	if end > len(results) {
		end = len(results)
	}
	paths := make([]string, end-start)
	for i, item := range results[start:end] {
		paths[i] = item.path
	}
	payload := map[string]any{"paths": paths}
	if end < len(results) {
		payload["nextOffset"] = end
	}
	b, err := json.Marshal(payload)
	return string(b), err
}
