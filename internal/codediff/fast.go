package codediff

import (
	"bytes"
	"container/list"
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

	maxDiffCacheSummaries    = 64
	maxDiffCacheParsed       = 64
	maxDiffCacheContents     = 64
	maxDiffCacheContentBytes = 32 << 20 // 32 MiB aggregate budget per content/patch store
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

type parsedDiffEntry struct {
	pd  *ParsedDiff
	raw string
}

type lruItem[V any] struct {
	key   string
	value V
	bytes int64
}

type lruCache[V any] struct {
	maxEntries int
	maxBytes   int64
	totalBytes int64
	items      map[string]*list.Element
	order      *list.List // front = MRU, back = LRU
}

func newLRUCache[V any](maxEntries int, maxBytes int64) *lruCache[V] {
	return &lruCache[V]{
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		items:      make(map[string]*list.Element),
		order:      list.New(),
	}
}

func (l *lruCache[V]) get(key string) (V, bool) {
	el, ok := l.items[key]
	if !ok {
		var zero V
		return zero, false
	}
	l.order.MoveToFront(el)
	return el.Value.(*lruItem[V]).value, true
}

func (l *lruCache[V]) put(key string, value V, sizeBytes int64) {
	if sizeBytes < 0 {
		sizeBytes = 0
	}
	if l.maxBytes > 0 && sizeBytes > l.maxBytes {
		l.deleteKey(key)
		return
	}
	if el, ok := l.items[key]; ok {
		item := el.Value.(*lruItem[V])
		l.totalBytes += sizeBytes - item.bytes
		item.value = value
		item.bytes = sizeBytes
		l.order.MoveToFront(el)
	} else {
		item := &lruItem[V]{key: key, value: value, bytes: sizeBytes}
		el := l.order.PushFront(item)
		l.items[key] = el
		l.totalBytes += sizeBytes
	}
	l.evict()
}

func (l *lruCache[V]) evict() {
	for (l.maxEntries > 0 && l.order.Len() > l.maxEntries) ||
		(l.maxBytes > 0 && l.totalBytes > l.maxBytes && l.order.Len() > 0) {
		back := l.order.Back()
		if back == nil {
			break
		}
		item := back.Value.(*lruItem[V])
		delete(l.items, item.key)
		l.totalBytes -= item.bytes
		l.order.Remove(back)
	}
}

func (l *lruCache[V]) deleteKey(key string) {
	el, ok := l.items[key]
	if !ok {
		return
	}
	item := el.Value.(*lruItem[V])
	delete(l.items, key)
	l.totalBytes -= item.bytes
	l.order.Remove(el)
}

func (l *lruCache[V]) deletePrefixExcluding(prefix, keepPrefix string) {
	for k := range l.items {
		if strings.HasPrefix(k, prefix) && (keepPrefix == "" || !strings.HasPrefix(k, keepPrefix)) {
			l.deleteKey(k)
		}
	}
}

func (l *lruCache[V]) clear() {
	l.items = make(map[string]*list.Element)
	l.order.Init()
	l.totalBytes = 0
}

func (l *lruCache[V]) len() int {
	return len(l.items)
}

func (l *lruCache[V]) bytes() int64 {
	return l.totalBytes
}

// DiffCache caches ChangeSummary and per-file ParsedDiff values keyed by
// (cwd, scope, baseCommit, fingerprint) with bounded LRU eviction so switching
// files or re-opening the Diff panel does zero redundant git calls without
// unbounded memory growth.
type DiffCache struct {
	mu        sync.Mutex
	summaries *lruCache[ChangeSummary]
	parsed    *lruCache[parsedDiffEntry]
	contents  *lruCache[FileContents]
}

// NewDiffCache constructs an empty thread-safe DiffCache.
func NewDiffCache() *DiffCache {
	c := &DiffCache{}
	c.initLocked()
	return c
}

func (c *DiffCache) initLocked() {
	if c.summaries == nil {
		c.summaries = newLRUCache[ChangeSummary](maxDiffCacheSummaries, 0)
	}
	if c.parsed == nil {
		c.parsed = newLRUCache[parsedDiffEntry](maxDiffCacheParsed, maxDiffCacheContentBytes)
	}
	if c.contents == nil {
		c.contents = newLRUCache[FileContents](maxDiffCacheContents, maxDiffCacheContentBytes)
	}
}

func (c *DiffCache) summaryKey(cwd string, scope DiffScope, baseCommit string) string {
	return filepath.Clean(cwd) + "\x00" + string(scope) + "\x00" + strings.TrimSpace(baseCommit)
}

func (c *DiffCache) fileKey(cwd string, scope DiffScope, baseCommit, fp, relPath string) string {
	return c.summaryKey(cwd, scope, baseCommit) + "\x00" + fp + "\x00" + filepath.ToSlash(relPath)
}

func (c *DiffCache) invalidateStaleScopeLocked(scopeKey, activeFP string) {
	scopePrefix := scopeKey + "\x00"
	keepPrefix := scopePrefix + activeFP + "\x00"
	c.parsed.deletePrefixExcluding(scopePrefix, keepPrefix)
	c.contents.deletePrefixExcluding(scopePrefix, keepPrefix)
}

// GetSummary returns a cached ChangeSummary if its fingerprint matches fp.
func (c *DiffCache) GetSummary(cwd string, scope DiffScope, baseCommit, fp string) (ChangeSummary, bool) {
	if c == nil || fp == "" {
		return ChangeSummary{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	sum, ok := c.summaries.get(c.summaryKey(cwd, scope, baseCommit))
	if !ok || sum.Fingerprint != fp {
		return ChangeSummary{}, false
	}
	return sum, true
}

// PutSummary stores a ChangeSummary in cache and evicts any stale per-file
// parsed/content entries for prior fingerprints in the same scope.
func (c *DiffCache) PutSummary(cwd string, scope DiffScope, baseCommit string, sum ChangeSummary) {
	if c == nil || sum.Fingerprint == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	key := c.summaryKey(cwd, scope, baseCommit)
	c.invalidateStaleScopeLocked(key, sum.Fingerprint)
	c.summaries.put(key, sum, 0)
}

// GetParsed returns a cached ParsedDiff and raw patch for a file under fingerprint fp.
func (c *DiffCache) GetParsed(cwd string, scope DiffScope, baseCommit, fp, relPath string) (*ParsedDiff, string, bool) {
	if c == nil || fp == "" {
		return nil, "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	entry, ok := c.parsed.get(c.fileKey(cwd, scope, baseCommit, fp, relPath))
	if !ok {
		return nil, "", false
	}
	return entry.pd, entry.raw, true
}

// PutParsed stores a ParsedDiff and raw patch in cache and invalidates stale
// entries for prior fingerprints in the same scope.
func (c *DiffCache) PutParsed(cwd string, scope DiffScope, baseCommit, fp, relPath string, pd *ParsedDiff, raw string) {
	if c == nil || fp == "" || pd == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	scopeKey := c.summaryKey(cwd, scope, baseCommit)
	c.invalidateStaleScopeLocked(scopeKey, fp)
	k := c.fileKey(cwd, scope, baseCommit, fp, relPath)
	c.parsed.put(k, parsedDiffEntry{pd: pd, raw: raw}, int64(len(raw)))
}

// GetContents returns cached old/new file texts for a file under fingerprint fp.
func (c *DiffCache) GetContents(cwd string, scope DiffScope, baseCommit, fp, relPath string) (FileContents, bool) {
	if c == nil || fp == "" {
		return FileContents{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	return c.contents.get(c.fileKey(cwd, scope, baseCommit, fp, relPath))
}

// PutContents stores old/new file texts in cache and invalidates stale entries
// for prior fingerprints in the same scope.
func (c *DiffCache) PutContents(cwd string, scope DiffScope, baseCommit, fp, relPath string, fc FileContents) {
	if c == nil || fp == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	scopeKey := c.summaryKey(cwd, scope, baseCommit)
	c.invalidateStaleScopeLocked(scopeKey, fp)
	k := c.fileKey(cwd, scope, baseCommit, fp, relPath)
	c.contents.put(k, fc, int64(len(fc.OldText)+len(fc.NewText)))
}

// Clear drops all cached summaries and parsed diffs.
func (c *DiffCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	c.summaries.clear()
	c.parsed.clear()
	c.contents.clear()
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

	for i := range files {
		if !files[i].IsBinary && IsUnpreviewableFile(repoTop, files[i].Path, files[i].Status, false) {
			files[i].IsBinary = true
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
			IsBinary:  IsUnpreviewableFile(cwd, fc.Path, code, fc.IsBinary),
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
