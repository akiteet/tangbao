package codediff

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// maxFastPatchReadBytes caps raw file/patch reads for single-file diff preview
	// so multi-megabyte generated files load instantly without memory spikes.
	maxFastPatchReadBytes = 512 << 10 // 512 KiB
)

// FileSummary holds lightweight per-file metadata returned by ListChanges
// without eagerly computing full patches for every changed file.
type FileSummary struct {
	Path      string
	OldPath   string
	Status    string // "M", "A", "D", "R", "??", "U"
	Additions int
	Deletions int
	IsBinary  bool
}

// ChangeSummary holds the fast, cached directory-level diff listing.
type ChangeSummary struct {
	IsGit       bool
	Fingerprint string
	HeadRef     string
	BaseRef     string
	Files       []FileSummary
}

type FileContents struct {
	OldText  string
	NewText  string
	IsBinary bool
}

// DiffCache caches ChangeSummary and per-file ParsedDiff values keyed by
// (cwd, scope, baseCommit, fingerprint) so switching files or re-opening the
// Diff panel does zero redundant git calls and zero redundant parsing.
type DiffCache struct {
	mu        sync.RWMutex
	summaries map[string]ChangeSummary
	parsed    map[string]*ParsedDiff
	rawPatch  map[string]string
	contents  map[string]FileContents
}

// NewDiffCache constructs an empty thread-safe DiffCache.
func NewDiffCache() *DiffCache {
	return &DiffCache{
		summaries: make(map[string]ChangeSummary),
		parsed:    make(map[string]*ParsedDiff),
		rawPatch:  make(map[string]string),
		contents:  make(map[string]FileContents),
	}
}

func (c *DiffCache) summaryKey(cwd string, scope DiffScope, baseCommit string) string {
	return filepath.Clean(cwd) + "\x00" + string(scope) + "\x00" + strings.TrimSpace(baseCommit)
}

func (c *DiffCache) fileKey(cwd string, scope DiffScope, baseCommit, fp, relPath string) string {
	return c.summaryKey(cwd, scope, baseCommit) + "\x00" + fp + "\x00" + filepath.ToSlash(relPath)
}

// GetSummary returns a cached ChangeSummary if its fingerprint matches fp.
func (c *DiffCache) GetSummary(cwd string, scope DiffScope, baseCommit, fp string) (ChangeSummary, bool) {
	if c == nil || fp == "" {
		return ChangeSummary{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	sum, ok := c.summaries[c.summaryKey(cwd, scope, baseCommit)]
	if !ok || sum.Fingerprint != fp {
		return ChangeSummary{}, false
	}
	return sum, true
}

// PutSummary stores a ChangeSummary in cache.
func (c *DiffCache) PutSummary(cwd string, scope DiffScope, baseCommit string, sum ChangeSummary) {
	if c == nil || sum.Fingerprint == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := c.summaryKey(cwd, scope, baseCommit)
	if prev, ok := c.summaries[key]; ok && prev.Fingerprint != sum.Fingerprint {
		// Evict stale per-file entries for the previous fingerprint.
		stalePrefix := key + "\x00" + prev.Fingerprint + "\x00"
		for k := range c.parsed {
			if strings.HasPrefix(k, stalePrefix) {
				delete(c.parsed, k)
				delete(c.rawPatch, k)
				delete(c.contents, k)
			}
		}
	}
	c.summaries[key] = sum
}

// GetParsed returns a cached ParsedDiff and raw patch for a file under fingerprint fp.
func (c *DiffCache) GetParsed(cwd string, scope DiffScope, baseCommit, fp, relPath string) (*ParsedDiff, string, bool) {
	if c == nil || fp == "" {
		return nil, "", false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	k := c.fileKey(cwd, scope, baseCommit, fp, relPath)
	pd, ok := c.parsed[k]
	if !ok {
		return nil, "", false
	}
	return pd, c.rawPatch[k], true
}

// PutParsed stores a ParsedDiff and raw patch in cache.
func (c *DiffCache) PutParsed(cwd string, scope DiffScope, baseCommit, fp, relPath string, pd *ParsedDiff, raw string) {
	if c == nil || fp == "" || pd == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.parsed) > 128 {
		c.parsed = make(map[string]*ParsedDiff)
		c.rawPatch = make(map[string]string)
	}
	k := c.fileKey(cwd, scope, baseCommit, fp, relPath)
	c.parsed[k] = pd
	c.rawPatch[k] = raw
}

// GetContents returns cached old/new file texts for a file under fingerprint fp.
func (c *DiffCache) GetContents(cwd string, scope DiffScope, baseCommit, fp, relPath string) (FileContents, bool) {
	if c == nil || fp == "" {
		return FileContents{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	fc, ok := c.contents[c.fileKey(cwd, scope, baseCommit, fp, relPath)]
	return fc, ok
}

// PutContents stores old/new file texts in cache.
func (c *DiffCache) PutContents(cwd string, scope DiffScope, baseCommit, fp, relPath string, fc FileContents) {
	if c == nil || fp == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.contents) > 128 {
		c.contents = make(map[string]FileContents)
	}
	c.contents[c.fileKey(cwd, scope, baseCommit, fp, relPath)] = fc
}

// Clear drops all cached summaries and parsed diffs.
func (c *DiffCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.summaries = make(map[string]ChangeSummary)
	c.parsed = make(map[string]*ParsedDiff)
	c.rawPatch = make(map[string]string)
	c.contents = make(map[string]FileContents)
}

// ListChanges returns the list of changed files for cwd using fast native git
// commands (NO `git add -A`, NO temp index write-tree, NO per-file patch loop).
// When cache is non-nil and the lightweight workspace fingerprint is unchanged,
// the cached ChangeSummary is returned immediately.
func ListChanges(
	ctx context.Context,
	cwd string,
	scope DiffScope,
	baseCommit string,
	plainBaseline *TurnBoundarySnapshot,
	cache *DiffCache,
) (ChangeSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ChangeSummary{}, fmt.Errorf("cwd required")
	}
	if scope == "" {
		scope = ScopeWorkingTree
	}

	repoTop, topErr := gitRepoTop(ctx, cwd)
	if topErr != nil {
		if strings.Contains(strings.ToLower(topErr.Error()), "not a git repository") {
			return listPlainChanges(ctx, cwd, plainBaseline, cache)
		}
		return ChangeSummary{}, topErr
	}

	headRef := ""
	if out, err := gitExec(ctx, repoTop, "rev-parse", "--verify", "HEAD"); err == nil {
		headRef = strings.TrimSpace(string(out))
	}

	// Fast status probe: 1 git command.
	statusOut, err := gitExec(ctx, repoTop, "status", "--porcelain=v1", "-z")
	if err != nil {
		return ChangeSummary{}, err
	}

	effectiveBase := headRef
	if scope == ScopeTaskBaseline && strings.TrimSpace(baseCommit) != "" {
		effectiveBase = strings.TrimSpace(baseCommit)
	}

	// Build a lightweight fingerprint from HEAD + baseRef + status porcelain + mtime/size of dirty files.
	fp := computeFastGitFingerprint(repoTop, headRef, effectiveBase, statusOut)
	if cached, ok := cache.GetSummary(cwd, scope, baseCommit, fp); ok {
		return cached, nil
	}

	var files []FileSummary
	if scope == ScopeTaskBaseline && effectiveBase != "" && effectiveBase != headRef {
		files, err = listGitBranchChanges(ctx, repoTop, effectiveBase, statusOut)
		if err != nil {
			return ChangeSummary{}, err
		}
	} else {
		files = parseGitPorcelainEntries(statusOut)
		// Enrich tracked files with +/- line stats in ONE fast git call.
		if len(files) > 0 && headRef != "" {
			if numOut, numErr := gitExec(ctx, repoTop, "diff", "--numstat", "-z", headRef); numErr == nil {
				applyNumstat(files, numOut)
			}
		}
	}

	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	sum := ChangeSummary{
		IsGit:       true,
		Fingerprint: fp,
		HeadRef:     headRef,
		BaseRef:     effectiveBase,
		Files:       files,
	}
	cache.PutSummary(cwd, scope, baseCommit, sum)
	return sum, nil
}

// LoadParsedFileDiff loads and pre-parses ONLY the requested file's diff,
// consulting cache first so switching between files is instantaneous.
func LoadParsedFileDiff(
	ctx context.Context,
	cwd string,
	scope DiffScope,
	baseCommit string,
	fingerprint string,
	relPath string,
	status string,
	plainBaseline *TurnBoundarySnapshot,
	cache *DiffCache,
) (*ParsedDiff, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if cwd == "" || relPath == "" {
		return &ParsedDiff{Path: relPath}, "", nil
	}
	if scope == "" {
		scope = ScopeWorkingTree
	}

	if pd, raw, ok := cache.GetParsed(cwd, scope, baseCommit, fingerprint, relPath); ok {
		return pd, raw, nil
	}

	repoTop, topErr := gitRepoTop(ctx, cwd)
	if topErr != nil {
		if strings.Contains(strings.ToLower(topErr.Error()), "not a git repository") {
			raw := buildSinglePlainFilePatch(cwd, relPath, plainBaseline)
			pd := ParseUnifiedDiff(relPath, raw, DefaultMaxDiffLines, DefaultMaxLineRunes)
			cache.PutParsed(cwd, scope, baseCommit, fingerprint, relPath, pd, raw)
			return pd, raw, nil
		}
		return nil, "", topErr
	}

	var raw string
	var err error
	if status == "??" {
		// Build added-file unified patch directly in Go (no temp git index spawn!).
		raw, err = buildUntrackedFilePatch(repoTop, relPath)
	} else {
		raw, err = loadSingleGitFilePatch(ctx, repoTop, scope, baseCommit, relPath)
	}
	if err != nil {
		return nil, "", err
	}
	if raw == "" && (status == "A" || status == "??") {
		raw, _ = buildUntrackedFilePatch(repoTop, relPath)
	}

	pd := ParseUnifiedDiff(relPath, raw, DefaultMaxDiffLines, DefaultMaxLineRunes)
	cache.PutParsed(cwd, scope, baseCommit, fingerprint, relPath, pd, raw)
	return pd, raw, nil
}

// LoadFileDiffContents loads bounded UTF-8 old/new full-file texts for relPath
// so UI diff viewers can render syntax-highlighted diffs with collapsible context
// and per-hunk revert.
func LoadFileDiffContents(
	ctx context.Context,
	cwd string,
	scope DiffScope,
	baseCommit string,
	fingerprint string,
	relPath string,
	status string,
	plainBaseline *TurnBoundarySnapshot,
	cache *DiffCache,
) (oldText, newText string, isBinary bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if cwd == "" || relPath == "" {
		return "", "", false, nil
	}
	if scope == "" {
		scope = ScopeWorkingTree
	}
	if fc, ok := cache.GetContents(cwd, scope, baseCommit, fingerprint, relPath); ok {
		return fc.OldText, fc.NewText, fc.IsBinary, nil
	}

	readLimited := func(data []byte) (string, bool) {
		if len(data) > maxFastPatchReadBytes {
			data = data[:maxFastPatchReadBytes]
		}
		if len(data) == 0 {
			return "", false
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return "", true
		}
		return string(data), false
	}

	readDiskFile := func(root string) (string, bool, error) {
		full := filepath.Join(root, filepath.FromSlash(relPath))
		f, err := os.Open(full)
		if err != nil {
			if os.IsNotExist(err) {
				return "", false, nil
			}
			return "", false, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxFastPatchReadBytes+1))
		if err != nil {
			return "", false, err
		}
		txt, bin := readLimited(data)
		return txt, bin, nil
	}

	repoTop, topErr := gitRepoTop(ctx, cwd)
	if topErr != nil {
		if strings.Contains(strings.ToLower(topErr.Error()), "not a git repository") {
			if plainBaseline != nil {
				if prev, ok := plainBaseline.PlainFiles[relPath]; ok {
					oldText = prev.Content
				}
			}
			var bin bool
			if !strings.Contains(status, "D") {
				var readErr error
				newText, bin, readErr = readDiskFile(cwd)
				if readErr != nil {
					return "", "", false, readErr
				}
			}
			if bin {
				oldText, newText = "", ""
			}
			cache.PutContents(cwd, scope, baseCommit, fingerprint, relPath, FileContents{
				OldText:  oldText,
				NewText:  newText,
				IsBinary: bin,
			})
			return oldText, newText, bin, nil
		}
		return "", "", false, topErr
	}

	isNew := status == "??" || strings.Contains(status, "A")
	isDeleted := strings.Contains(status, "D")

	if !isNew {
		ref := "HEAD"
		if scope == ScopeTaskBaseline && strings.TrimSpace(baseCommit) != "" {
			ref = strings.TrimSpace(baseCommit)
		}
		hasRef := true
		if ref == "HEAD" {
			if _, revErr := gitExec(ctx, repoTop, "rev-parse", "--verify", "HEAD"); revErr != nil {
				hasRef = false
			}
		}
		var rawOld []byte
		if hasRef {
			if out, showErr := gitExec(ctx, repoTop, "show", ref+":"+relPath); showErr == nil {
				rawOld = out
			}
		}
		if len(rawOld) == 0 && !hasRef {
			if out, showErr := gitExec(ctx, repoTop, "show", ":"+relPath); showErr == nil {
				rawOld = out
			}
		}
		var oldBin bool
		oldText, oldBin = readLimited(rawOld)
		if oldBin {
			isBinary = true
		}
	}

	if !isDeleted && !isBinary {
		var newBin bool
		var readErr error
		newText, newBin, readErr = readDiskFile(repoTop)
		if readErr != nil {
			return "", "", false, readErr
		}
		if newBin {
			isBinary = true
		}
	}

	if isBinary {
		oldText, newText = "", ""
	}
	cache.PutContents(cwd, scope, baseCommit, fingerprint, relPath, FileContents{
		OldText:  oldText,
		NewText:  newText,
		IsBinary: isBinary,
	})
	return oldText, newText, isBinary, nil
}

// WriteRevertedFile persists the reverted buffer bytes for relPath back to disk
// (resolving the git repository root when inside a git repo), removing newly
// created/untracked files when their reverted content is completely empty.
func WriteRevertedFile(ctx context.Context, cwd, relPath, status string, content []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if cwd == "" || relPath == "" {
		return fmt.Errorf("invalid revert target")
	}
	root := cwd
	if repoTop, err := gitRepoTop(ctx, cwd); err == nil && repoTop != "" {
		root = repoTop
	}
	full := filepath.Join(root, filepath.FromSlash(relPath))
	if (status == "??" || strings.Contains(status, "A")) && len(content) == 0 {
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(full); err == nil {
		mode = info.Mode()
	}
	return os.WriteFile(full, content, mode)
}

func computeFastGitFingerprint(repoTop, headRef, baseRef string, statusOut []byte) string {
	h := sha256.New()
	h.Write([]byte(headRef))
	h.Write([]byte{0})
	h.Write([]byte(baseRef))
	h.Write([]byte{0})
	h.Write(statusOut)
	h.Write([]byte{0})

	// Stat only the changed paths listed in statusOut so edits to already-dirty
	// files immediately bust the cache without scanning the entire repository.
	entries := parseGitPorcelainEntries(statusOut)
	for _, e := range entries {
		full := filepath.Join(repoTop, filepath.FromSlash(e.Path))
		if info, err := os.Lstat(full); err == nil {
			fmt.Fprintf(h, "%s:%d:%d\n", e.Path, info.Size(), info.ModTime().UnixNano())
		} else {
			fmt.Fprintf(h, "%s:missing\n", e.Path)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

func parseGitPorcelainEntries(statusOut []byte) []FileSummary {
	parts := bytes.Split(statusOut, []byte{0})
	out := make([]FileSummary, 0, len(parts))
	for i := 0; i < len(parts); i++ {
		rec := string(parts[i])
		if len(rec) < 4 {
			continue
		}
		code := strings.TrimSpace(rec[:2])
		name := filepath.ToSlash(rec[3:])
		var oldPath string
		if strings.HasPrefix(code, "R") || strings.HasPrefix(code, "C") {
			if i+1 < len(parts) {
				oldPath = filepath.ToSlash(string(parts[i+1]))
				i++
			}
		}
		if name == "" {
			continue
		}
		out = append(out, FileSummary{
			Path:    name,
			OldPath: oldPath,
			Status:  code,
		})
	}
	return out
}

func listGitBranchChanges(ctx context.Context, repoTop, baseRef string, statusOut []byte) ([]FileSummary, error) {
	nameStatusOut, err := gitExec(ctx, repoTop, "diff", "--name-status", "-M", "-z", baseRef)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]FileSummary)
	parts := bytes.Split(nameStatusOut, []byte{0})
	for i := 0; i < len(parts); i++ {
		code := string(parts[i])
		if code == "" {
			continue
		}
		var fs FileSummary
		switch {
		case strings.HasPrefix(code, "R"):
			if i+2 >= len(parts) {
				break
			}
			fs.Status = "R"
			fs.OldPath = filepath.ToSlash(string(parts[i+1]))
			fs.Path = filepath.ToSlash(string(parts[i+2]))
			i += 2
		case strings.HasPrefix(code, "C"):
			if i+2 >= len(parts) {
				break
			}
			fs.Status = "A"
			fs.Path = filepath.ToSlash(string(parts[i+2]))
			i += 2
		default:
			if i+1 >= len(parts) {
				break
			}
			fs.Status = string(code[0])
			fs.Path = filepath.ToSlash(string(parts[i+1]))
			i++
		}
		if fs.Path != "" {
			byPath[fs.Path] = fs
		}
	}

	// Include untracked files from statusOut.
	for _, e := range parseGitPorcelainEntries(statusOut) {
		if e.Status == "??" {
			if _, exists := byPath[e.Path]; !exists {
				byPath[e.Path] = e
			}
		}
	}

	out := make([]FileSummary, 0, len(byPath))
	for _, f := range byPath {
		out = append(out, f)
	}
	if len(out) > 0 {
		if numOut, numErr := gitExec(ctx, repoTop, "diff", "--numstat", "-M", "-z", baseRef); numErr == nil {
			applyNumstat(out, numOut)
		}
	}
	return out, nil
}

func applyNumstat(files []FileSummary, numstatOut []byte) {
	type stat struct {
		add, del int
		binary   bool
	}
	stats := make(map[string]stat)
	parts := bytes.Split(numstatOut, []byte{0})
	for i := 0; i < len(parts); i++ {
		rec := string(parts[i])
		if rec == "" {
			continue
		}
		fields := strings.SplitN(rec, "\t", 3)
		if len(fields) < 3 {
			continue
		}
		path := filepath.ToSlash(fields[2])
		if path == "" && i+2 < len(parts) {
			path = filepath.ToSlash(string(parts[i+2]))
			i += 2
		}
		if fields[0] == "-" && fields[1] == "-" {
			stats[path] = stat{binary: true}
		} else {
			a, _ := strconv.Atoi(fields[0])
			d, _ := strconv.Atoi(fields[1])
			stats[path] = stat{add: a, del: d}
		}
	}
	for i := range files {
		if st, ok := stats[files[i].Path]; ok {
			files[i].Additions = st.add
			files[i].Deletions = st.del
			files[i].IsBinary = st.binary
		}
	}
}

func loadSingleGitFilePatch(ctx context.Context, repoTop string, scope DiffScope, baseCommit, relPath string) (string, error) {
	ref := "HEAD"
	if scope == ScopeTaskBaseline && strings.TrimSpace(baseCommit) != "" {
		ref = strings.TrimSpace(baseCommit)
	}
	hasRef := true
	if ref == "HEAD" {
		if _, err := gitExec(ctx, repoTop, "rev-parse", "--verify", "HEAD"); err != nil {
			hasRef = false
		}
	}

	var args []string
	if hasRef {
		args = []string{"diff", "--no-ext-diff", ref, "--", relPath}
	} else {
		args = []string{"diff", "--no-ext-diff", "--", relPath}
	}
	out, err := gitExec(ctx, repoTop, args...)
	if err != nil {
		return "", err
	}
	if len(out) == 0 && !hasRef {
		out, err = gitExec(ctx, repoTop, "diff", "--cached", "--no-ext-diff", "--", relPath)
		if err != nil {
			return "", err
		}
	}
	if len(out) > maxFastPatchReadBytes {
		out = out[:maxFastPatchReadBytes]
	}
	return string(out), nil
}

func buildUntrackedFilePatch(repoTop, relPath string) (string, error) {
	full := filepath.Join(repoTop, filepath.FromSlash(relPath))
	f, err := os.Open(full)
	if err != nil {
		return "", err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxFastPatchReadBytes+1))
	if err != nil {
		return "", err
	}
	truncated := len(data) > maxFastPatchReadBytes
	if truncated {
		data = data[:maxFastPatchReadBytes]
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return fmt.Sprintf("diff --git a/%s b/%s\nnew file mode 100644\nBinary files /dev/null and b/%s differ\n", relPath, relPath, relPath), nil
	}
	patch, _, _ := buildPlainPatch(relPath, "", string(data), "added")
	if truncated {
		patch += "+…（文件超过 512 KiB，后续内容已省略）\n"
	}
	return patch, nil
}

func listPlainChanges(ctx context.Context, cwd string, plainBaseline *TurnBoundarySnapshot, cache *DiffCache) (ChangeSummary, error) {
	cur, err := scanPlainDir(ctx, cwd)
	if err != nil {
		return ChangeSummary{}, err
	}
	var base map[string]PlainFileSnapshot
	if plainBaseline != nil {
		base = plainBaseline.PlainFiles
	}
	changes := diffPlainMaps(base, cur)
	h := sha256.New()
	files := make([]FileSummary, 0, len(changes))
	for _, fc := range changes {
		code := "M"
		switch fc.Status {
		case "added":
			code = "A"
		case "deleted":
			code = "D"
		case "renamed":
			code = "R"
		}
		files = append(files, FileSummary{
			Path:      fc.Path,
			OldPath:   fc.OldPath,
			Status:    code,
			Additions: fc.Additions,
			Deletions: fc.Deletions,
			IsBinary:  fc.IsBinary,
		})
		fmt.Fprintf(h, "%s:%s:%d:%d\n", fc.Path, code, fc.Additions, fc.Deletions)
	}
	fp := "plain:" + hex.EncodeToString(h.Sum(nil))[:20]
	sum := ChangeSummary{
		IsGit:       false,
		Fingerprint: fp,
		Files:       files,
	}
	// Populate parsed cache entries for plain changes too so file selection is instant.
	cache.PutSummary(cwd, ScopeWorkingTree, "", sum)
	for _, fc := range changes {
		pd := ParseUnifiedDiff(fc.Path, fc.Patch, DefaultMaxDiffLines, DefaultMaxLineRunes)
		cache.PutParsed(cwd, ScopeWorkingTree, "", fp, fc.Path, pd, fc.Patch)
	}
	return sum, nil
}

func buildSinglePlainFilePatch(cwd, relPath string, plainBaseline *TurnBoundarySnapshot) string {
	var oldText string
	var inBefore bool
	if plainBaseline != nil {
		if prev, ok := plainBaseline.PlainFiles[relPath]; ok {
			oldText = prev.Content
			inBefore = true
		}
	}
	full := filepath.Join(cwd, filepath.FromSlash(relPath))
	data, err := os.ReadFile(full)
	if err != nil {
		if inBefore {
			patch, _, _ := buildPlainPatch(relPath, oldText, "", "deleted")
			return patch
		}
		return ""
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return fmt.Sprintf("Binary files a/%s and b/%s differ\n", relPath, relPath)
	}
	status := "modified"
	if !inBefore {
		status = "added"
	}
	patch, _, _ := buildPlainPatch(relPath, oldText, string(data), status)
	return patch
}
