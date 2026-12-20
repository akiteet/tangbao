package nativeui

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/codediff"
	"tangbao/internal/git"
)

const (
	diffNarrowThresholdDIP = float32(720)
	diffLineHeightRatio    = cds.LineHeightCode // multiplier of font size (13 * 1.55 ≈ 20 DIPs/line)
	nonGitDirTooltip       = "非 git 目录"
	diffDebounceWindow     = 250 * time.Millisecond
	diffDefaultFileListPct = float32(24)
	diffMinFileListPct     = float32(14)
	diffMaxFileListPct     = float32(42)
)

// workspaceDiffState holds shared Git diff & main-pane file preview overlay state
// reused by both Code and Bot workspaces.
// Never stores ui.Element or *ui.Context across frames.
type workspaceDiffState struct {
	showDiff          bool
	diffProject       string
	diffEntries       []git.Entry
	diffLoading       bool
	diffErr           string
	diffNotGit        bool
	diffCheckedDir    string
	diffChecking      bool
	diffStatusSeq     uint64
	diffFileSeq       uint64
	diffActivePath    string
	diffRaw           string
	diffRawLines      []string
	diffRawLinesSrc   string
	diffRawList       ui.ListState
	diffHasPatch      bool
	diffOldText       string
	diffNewText       string
	diffIsBinary      bool
	diffExpandAll     bool
	diffHunkIdx       int
	diffState         editor.DiffState
	diffLayoutManual    bool
	diffManualLayout    editor.DiffLayout
	fileTreeCollapsed   bool
	showHiddenDiffFiles bool

	// Code workspace diff options & fast async/cached/virtualized state.
	enableCodeADE         bool
	allowNonGit           bool
	diffScope             codediff.DiffScope
	diffFingerprint       string
	diffHeadRef           string
	diffBaseRef           string
	diffFileStats         map[string]codediff.FileSummary
	diffCache             *codediff.DiffCache
	diffParsed            *codediff.ParsedDiff
	diffParsedRaw         string
	diffStatusInFlightKey string
	diffFileInFlightKey   string
	diffLastFetchKey      string
	diffLastFetchAt       time.Time
	diffFileList          ui.ListState
	diffFileListPct       float32

	// Per-frame render caches keyed by theme / buffer versions.
	diffThemeValid     bool
	diffThemeDark      bool
	diffThemeAccent    string
	diffTheme          *editor.Theme
	diffSepValid       bool
	diffSepDark        bool
	diffSepAccent      string
	diffSepFn          func(c *ui.Context, sep ui.Element, s *editor.DiffSeparator)
	diffHunkCountValid bool
	diffHunkOldBuf     *editor.Buffer
	diffHunkNewBuf     *editor.Buffer
	diffHunkOldVer     uint64
	diffHunkNewVer     uint64
	diffHunkCount      int

	// Test observability / async test hook.
	diffForceAsync bool
	diffLastOnUI   func(func())
}

func isNotGitRepoErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "not a git repository")
}

func (ds *workspaceDiffState) ensureCache() *codediff.DiffCache {
	if ds.diffCache == nil {
		ds.diffCache = codediff.NewDiffCache()
	}
	return ds.diffCache
}

func (ds *workspaceDiffState) resetDiff() {
	ds.diffStatusSeq++
	ds.diffFileSeq++
	ds.diffProject = ""
	ds.diffEntries = nil
	ds.diffLoading = false
	ds.diffErr = ""
	ds.diffNotGit = false
	ds.diffCheckedDir = ""
	ds.diffChecking = false
	ds.diffActivePath = ""
	ds.diffRaw = ""
	ds.diffRawLines = nil
	ds.diffRawLinesSrc = ""
	ds.diffRawList = ui.ListState{}
	ds.diffHasPatch = false
	ds.diffOldText = ""
	ds.diffNewText = ""
	ds.diffIsBinary = false
	ds.diffHunkIdx = 0
	ds.diffHunkCountValid = false
	ds.diffHunkCount = 0
	ds.diffState = editor.DiffState{NoScrollbarMarks: true}
	ds.diffFingerprint = ""
	ds.diffHeadRef = ""
	ds.diffBaseRef = ""
	ds.diffFileStats = nil
	ds.diffParsed = nil
	ds.diffParsedRaw = ""
	ds.diffStatusInFlightKey = ""
	ds.diffFileInFlightKey = ""
	ds.diffLastFetchKey = ""
	ds.diffLastFetchAt = time.Time{}
	ds.showHiddenDiffFiles = false
}

func isDiffEntryUnpreviewable(entry git.Entry, stats map[string]codediff.FileSummary) bool {
	if entry.IsBinary {
		return true
	}
	if st, ok := stats[entry.Path]; ok && st.IsBinary {
		return true
	}
	return codediff.IsKnownUnpreviewableExt(entry.Path)
}

func partitionDiffEntries(entries []git.Entry, stats map[string]codediff.FileSummary) (previewable, hidden []git.Entry) {
	for _, entry := range entries {
		if isDiffEntryUnpreviewable(entry, stats) {
			hidden = append(hidden, entry)
		} else {
			previewable = append(previewable, entry)
		}
	}
	return previewable, hidden
}

func enrichDiffEntriesPreviewability(dir string, entries []git.Entry) []git.Entry {
	if len(entries) == 0 {
		return entries
	}
	out := make([]git.Entry, len(entries))
	copy(out, entries)
	for i := range out {
		if !out[i].IsBinary && codediff.IsUnpreviewableFile(dir, out[i].Path, out[i].Status, false) {
			out[i].IsBinary = true
		}
	}
	return out
}

func splitDiffRawLines(raw string) []string {
	if raw == "" {
		return nil
	}
	trimmed := strings.TrimSuffix(raw, "\n")
	lines := strings.Split(trimmed, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

func (ds *workspaceDiffState) syncDiffRawLines(raw string) {
	if raw == "" {
		ds.diffRawLines = nil
		ds.diffRawLinesSrc = ""
		ds.diffRawList = ui.ListState{}
		return
	}
	if ds.diffRawLinesSrc == raw && ds.diffRawLines != nil {
		return
	}
	ds.diffRawLines = splitDiffRawLines(raw)
	ds.diffRawLinesSrc = raw
	ds.diffRawList = ui.ListState{}
}

func (ds *workspaceDiffState) setActiveDiffData(relPath, raw, oldText, newText string, isBinary bool, pd *codediff.ParsedDiff) {
	if relPath != "" && codediff.IsKnownUnpreviewableExt(relPath) {
		isBinary = true
		oldText = ""
		newText = ""
	}
	changedPath := ds.diffActivePath != relPath
	ds.diffActivePath = relPath
	ds.diffRaw = raw
	ds.syncDiffRawLines(raw)
	ds.diffOldText = oldText
	ds.diffNewText = newText
	ds.diffIsBinary = isBinary
	ds.diffParsed = pd
	ds.diffParsedRaw = raw
	if changedPath {
		ds.diffHunkIdx = 0
	}
	ds.diffHunkCountValid = false

	if isBinary {
		ds.diffHasPatch = false
		ds.diffState.Old = nil
		ds.diffState.New = nil
		return
	}

	lang := editor.LanguageFor(relPath)
	if oldText != "" || newText != "" {
		oldBuf := editor.NewBuffer(oldText)
		newBuf := editor.NewBuffer(newText)
		if lang != nil {
			oldBuf.SetLanguage(lang)
			newBuf.SetLanguage(lang)
		}
		ds.diffState.Old = oldBuf
		ds.diffState.New = newBuf
		ds.diffHasPatch = true
		return
	}

	if raw != "" {
		if patches, err := editor.ParsePatch(raw); err == nil && len(patches) > 0 && !patches[0].Binary {
			ds.diffState.SetPatch(patches[0])
			if lang != nil {
				if ds.diffState.Old != nil {
					ds.diffState.Old.SetLanguage(lang)
				}
				if ds.diffState.New != nil {
					ds.diffState.New.SetLanguage(lang)
				}
			}
			ds.diffHasPatch = true
			return
		}
	}

	ds.diffState.Old = nil
	ds.diffState.New = nil
	ds.diffHasPatch = pd != nil && (len(pd.UnifiedRows) > 0 || pd.Binary)
}

func (ds *workspaceDiffState) invalidateDiffCheck() {
	ds.diffCheckedDir = ""
	ds.diffLastFetchKey = ""
	ds.diffLastFetchAt = time.Time{}
}

func (ds *workspaceDiffState) hasMainOverlay(files *workspaceFilesState) bool {
	return ds.showDiff || (files != nil && files.selectedPath != "")
}

func (ds *workspaceDiffState) activeBranchBase(a *App) string {
	if !ds.enableCodeADE || a == nil {
		return ""
	}
	task := a.activeCodeTask()
	if task == nil {
		return ""
	}
	base := strings.TrimSpace(task.BaseCommit)
	if base == "" || strings.EqualFold(base, "HEAD") {
		return ""
	}
	return base
}

func (ds *workspaceDiffState) canCompareBranch(a *App) bool {
	base := ds.activeBranchBase(a)
	if base == "" || ds.diffNotGit {
		return false
	}
	if ds.diffHeadRef != "" && strings.EqualFold(ds.diffHeadRef, base) {
		return false
	}
	return true
}

func (ds *workspaceDiffState) activePlainBaseline(a *App) *codediff.TurnBoundarySnapshot {
	if !ds.enableCodeADE || a == nil {
		return nil
	}
	if task := a.activeCodeTask(); task != nil {
		if snap, ok := a.code.plainBaselines[task.ID]; ok && snap != nil {
			return snap
		}
	}
	return nil
}

func (ds *workspaceDiffState) dispatchUI(a *App, fn func()) {
	if ds.diffLastOnUI != nil {
		ds.diffLastOnUI(fn)
		return
	}
	a.runOnUI(fn)
}

func (ds *workspaceDiffState) runAsync(a *App) bool {
	return a.win != nil || ds.diffForceAsync
}

func (ds *workspaceDiffState) ensureStatus(a *App, dir string, stillActive func(string) bool) {
	if dir == "" {
		if ds.diffCheckedDir != "" || len(ds.diffEntries) > 0 || ds.diffProject != "" {
			ds.resetDiff()
		}
		ds.diffNotGit = true
		return
	}
	if !ds.allowNonGit && a.deps.Git == nil {
		ds.diffNotGit = false
		return
	}
	if ds.diffCheckedDir == dir {
		return
	}
	if ds.enableCodeADE {
		ds.fetchCodeDiff(a, dir, ds.showDiff, false, stillActive)
		return
	}
	ds.fetchStatus(a, dir, ds.showDiff, stillActive)
}

func (ds *workspaceDiffState) loadDiff(a *App, dir string, stillActive func(string) bool) {
	if dir == "" {
		return
	}
	if ds.enableCodeADE {
		ds.fetchCodeDiff(a, dir, true, true, stillActive)
		return
	}
	if a.deps.Git == nil {
		return
	}
	ds.fetchStatus(a, dir, true, stillActive)
}

func (ds *workspaceDiffState) refreshStatus(a *App, dir string, stillActive func(string) bool) {
	if dir == "" {
		ds.resetDiff()
		ds.diffNotGit = true
		return
	}
	ds.invalidateDiffCheck()
	if ds.enableCodeADE {
		ds.fetchCodeDiff(a, dir, ds.showDiff, true, stillActive)
		return
	}
	if a.deps.Git == nil {
		return
	}
	ds.fetchStatus(a, dir, ds.showDiff, stillActive)
}

type fileDiffPayload struct {
	parsed   *codediff.ParsedDiff
	raw      string
	oldText  string
	newText  string
	isBinary bool
	err      error
}

func loadFilePayload(
	ctx context.Context,
	dir string,
	scope codediff.DiffScope,
	baseCommit string,
	fingerprint string,
	relPath string,
	status string,
	plainBaseline *codediff.TurnBoundarySnapshot,
	cache *codediff.DiffCache,
) fileDiffPayload {
	if codediff.IsKnownUnpreviewableExt(relPath) {
		return fileDiffPayload{isBinary: true}
	}
	pd, raw, patchErr := codediff.LoadParsedFileDiff(ctx, dir, scope, baseCommit, fingerprint, relPath, status, plainBaseline, cache)
	if patchErr != nil {
		return fileDiffPayload{err: patchErr}
	}
	oldText, newText, isBin, contentErr := codediff.LoadFileDiffContents(ctx, dir, scope, baseCommit, fingerprint, relPath, status, plainBaseline, cache)
	if contentErr != nil {
		return fileDiffPayload{err: contentErr}
	}
	if pd != nil && pd.Binary {
		isBin = true
		oldText = ""
		newText = ""
	}
	return fileDiffPayload{
		parsed:   pd,
		raw:      raw,
		oldText:  oldText,
		newText:  newText,
		isBinary: isBin,
	}
}

// fetchCodeDiff loads changed file summary and active file diff contents asynchronously
// with dedup, debounce, generation tokens, and fingerprint-keyed caching.
func (ds *workspaceDiffState) fetchCodeDiff(a *App, dir string, loadFile, force bool, stillActive func(string) bool) {
	if dir == "" {
		ds.resetDiff()
		ds.diffNotGit = true
		return
	}
	if ds.diffScope == "" {
		ds.diffScope = codediff.ScopeWorkingTree
	}
	baseCommit := ""
	if ds.diffScope == codediff.ScopeTaskBaseline {
		baseCommit = ds.activeBranchBase(a)
		if baseCommit == "" {
			ds.diffScope = codediff.ScopeWorkingTree
		}
	}

	reqKey := fmt.Sprintf("%s|%s|%s|%t", dir, ds.diffScope, baseCommit, loadFile)
	if !force {
		if ds.diffChecking && ds.diffStatusInFlightKey == reqKey {
			return
		}
		if ds.diffLastFetchKey == reqKey && time.Since(ds.diffLastFetchAt) < diffDebounceWindow {
			return
		}
	}

	ds.diffStatusSeq++
	seq := ds.diffStatusSeq
	if ds.diffProject != dir {
		ds.diffEntries = nil
		ds.diffFileStats = nil
		ds.setActiveDiffData("", "", "", "", false, nil)
		ds.diffNotGit = false
		ds.diffFingerprint = ""
		ds.diffHeadRef = ""
		ds.diffBaseRef = ""
	}
	ds.diffCheckedDir = dir
	ds.diffProject = dir
	ds.diffErr = ""
	ds.diffChecking = true
	ds.diffStatusInFlightKey = reqKey
	if loadFile {
		ds.diffLoading = true
	}

	scope := ds.diffScope
	plainBaseline := ds.activePlainBaseline(a)
	cache := ds.ensureCache()
	wantPath := ds.diffActivePath
	skipGit := a.deps.Git == nil && !ds.runAsync(a)

	type codeDiffOutcome struct {
		sum        codediff.ChangeSummary
		activePath string
		payload    fileDiffPayload
		err        error
	}

	compute := func() codeDiffOutcome {
		if skipGit {
			return codeDiffOutcome{sum: codediff.ChangeSummary{IsGit: false}}
		}
		ctx := context.Background()
		sum, err := codediff.ListChanges(ctx, dir, scope, baseCommit, plainBaseline, cache)
		if err != nil {
			return codeDiffOutcome{err: err}
		}
		out := codeDiffOutcome{sum: sum}
		if !loadFile || len(sum.Files) == 0 {
			return out
		}
		chosen := sum.Files[0]
		picked := false
		for _, f := range sum.Files {
			if f.Path == wantPath {
				chosen = f
				picked = true
				break
			}
		}
		if !picked {
			for _, f := range sum.Files {
				if !f.IsBinary && !codediff.IsKnownUnpreviewableExt(f.Path) {
					chosen = f
					break
				}
			}
		}
		out.activePath = chosen.Path
		out.payload = loadFilePayload(ctx, dir, scope, baseCommit, sum.Fingerprint, chosen.Path, chosen.Status, plainBaseline, cache)
		if out.payload.err != nil {
			out.err = out.payload.err
		}
		return out
	}

	apply := func(out codeDiffOutcome) {
		ds.diffChecking = false
		ds.diffLoading = false
		ds.diffStatusInFlightKey = ""
		ds.diffLastFetchKey = reqKey
		ds.diffLastFetchAt = time.Now()
		if out.err != nil {
			ds.diffErr = out.err.Error()
			return
		}
		ds.diffErr = ""
		ds.diffNotGit = !out.sum.IsGit
		ds.diffFingerprint = out.sum.Fingerprint
		ds.diffHeadRef = out.sum.HeadRef
		ds.diffBaseRef = out.sum.BaseRef

		entries := make([]git.Entry, 0, len(out.sum.Files))
		stats := make(map[string]codediff.FileSummary, len(out.sum.Files))
		for _, f := range out.sum.Files {
			entries = append(entries, git.Entry{Path: f.Path, Status: f.Status, IsBinary: f.IsBinary})
			stats[f.Path] = f
		}
		ds.diffEntries = entries
		ds.diffFileStats = stats

		if len(entries) == 0 {
			ds.setActiveDiffData("", "", "", "", false, nil)
			return
		}
		if !loadFile {
			return
		}
		ds.setActiveDiffData(out.activePath, out.payload.raw, out.payload.oldText, out.payload.newText, out.payload.isBinary, out.payload.parsed)
	}

	if !ds.runAsync(a) {
		apply(compute())
		return
	}

	go func() {
		out := compute()
		ds.dispatchUI(a, func() {
			if seq != ds.diffStatusSeq || (stillActive != nil && !stillActive(dir)) {
				return
			}
			apply(out)
		})
	}()
}

// selectCodeDiffFile switches the active file in Code diff view, serving instantly
// from DiffCache when present and otherwise loading asynchronously.
func (ds *workspaceDiffState) selectCodeDiffFile(a *App, dir, relPath, status string, stillActive func(string) bool) {
	if dir == "" || relPath == "" {
		return
	}
	scope := ds.diffScope
	if scope == "" {
		scope = codediff.ScopeWorkingTree
	}
	baseCommit := ""
	if scope == codediff.ScopeTaskBaseline {
		baseCommit = ds.activeBranchBase(a)
	}
	cache := ds.ensureCache()
	if pd, raw, ok := cache.GetParsed(dir, scope, baseCommit, ds.diffFingerprint, relPath); ok {
		ds.diffFileSeq++
		seq := ds.diffFileSeq
		ds.diffLoading = false
		ds.diffErr = ""
		knownBin := codediff.IsKnownUnpreviewableExt(relPath) || pd.Binary
		if knownBin {
			ds.setActiveDiffData(relPath, raw, "", "", true, pd)
			return
		}
		if fc, okC := cache.GetContents(dir, scope, baseCommit, ds.diffFingerprint, relPath); okC {
			isBin := fc.IsBinary || knownBin
			oldText, newText := fc.OldText, fc.NewText
			if isBin {
				oldText, newText = "", ""
			}
			ds.setActiveDiffData(relPath, raw, oldText, newText, isBin, pd)
			return
		}
		// Serve the cached parsed patch immediately so switching files feels instant,
		// then load full file contents asynchronously for context expansion without
		// blocking the UI thread.
		ds.setActiveDiffData(relPath, raw, "", "", false, pd)
		fp := ds.diffFingerprint
		plainBaseline := ds.activePlainBaseline(a)
		if !ds.runAsync(a) {
			oldText, newText, isBin, _ := codediff.LoadFileDiffContents(context.Background(), dir, scope, baseCommit, fp, relPath, status, plainBaseline, cache)
			ds.setActiveDiffData(relPath, raw, oldText, newText, isBin || knownBin, pd)
			return
		}
		go func() {
			oldText, newText, isBin, err := codediff.LoadFileDiffContents(context.Background(), dir, scope, baseCommit, fp, relPath, status, plainBaseline, cache)
			if err != nil {
				return
			}
			ds.dispatchUI(a, func() {
				if seq != ds.diffFileSeq || ds.diffActivePath != relPath || (stillActive != nil && !stillActive(dir)) {
					return
				}
				ds.setActiveDiffData(relPath, raw, oldText, newText, isBin || knownBin, pd)
			})
		}()
		return
	}

	ds.diffFileSeq++
	seq := ds.diffFileSeq
	ds.diffActivePath = relPath
	ds.diffErr = ""
	ds.diffFileInFlightKey = dir + "|" + relPath
	fp := ds.diffFingerprint
	plainBaseline := ds.activePlainBaseline(a)

	apply := func(p fileDiffPayload) {
		ds.diffLoading = false
		ds.diffFileInFlightKey = ""
		if p.err != nil {
			ds.diffErr = p.err.Error()
			ds.setActiveDiffData(relPath, "", "", "", false, nil)
			return
		}
		ds.diffErr = ""
		ds.setActiveDiffData(relPath, p.raw, p.oldText, p.newText, p.isBinary, p.parsed)
	}

	if !ds.runAsync(a) {
		apply(loadFilePayload(context.Background(), dir, scope, baseCommit, fp, relPath, status, plainBaseline, cache))
		return
	}

	ds.diffLoading = true
	go func() {
		p := loadFilePayload(context.Background(), dir, scope, baseCommit, fp, relPath, status, plainBaseline, cache)
		ds.dispatchUI(a, func() {
			if seq != ds.diffFileSeq || ds.diffActivePath != relPath || (stillActive != nil && !stillActive(dir)) {
				return
			}
			apply(p)
		})
	}()
}

// fetchStatus handles Bot mode Git status via a.deps.Git.
func (ds *workspaceDiffState) fetchStatus(a *App, dir string, loadFile bool, stillActive func(string) bool) {
	if dir == "" {
		ds.resetDiff()
		ds.diffNotGit = true
		return
	}
	if a.deps.Git == nil {
		ds.diffErr = "Git 服务未启用"
		return
	}
	ds.diffStatusSeq++
	seq := ds.diffStatusSeq
	if ds.diffProject != dir {
		ds.diffEntries = nil
		ds.setActiveDiffData("", "", "", "", false, nil)
		ds.diffNotGit = false
	}
	ds.diffCheckedDir = dir
	ds.diffProject = dir
	ds.diffErr = ""
	ds.diffChecking = true
	if loadFile {
		ds.diffLoading = true
	}

	applyStatus := func(entries []git.Entry, err error) {
		ds.diffChecking = false
		if err != nil {
			ds.diffLoading = false
			ds.diffEntries = nil
			ds.setActiveDiffData("", "", "", "", false, nil)
			if isNotGitRepoErr(err) {
				ds.diffNotGit = true
				ds.diffErr = ""
				if !ds.allowNonGit {
					ds.showDiff = false
				}
			} else {
				ds.diffNotGit = false
				ds.diffErr = err.Error()
			}
			return
		}
		ds.diffNotGit = false
		ds.diffErr = ""
		ds.diffEntries = entries
		if len(entries) == 0 {
			ds.diffLoading = false
			ds.setActiveDiffData("", "", "", "", false, nil)
			return
		}
		if !loadFile {
			ds.diffLoading = false
			return
		}
		chosen := entries[0]
		picked := false
		for _, e := range entries {
			if e.Path == ds.diffActivePath {
				chosen = e
				picked = true
				break
			}
		}
		if !picked {
			for _, e := range entries {
				if !isDiffEntryUnpreviewable(e, ds.diffFileStats) {
					chosen = e
					break
				}
			}
		}
		ds.loadFileDiffWithStatus(a, dir, chosen.Path, chosen.Status, stillActive)
	}

	if !ds.runAsync(a) {
		entries, err := a.deps.Git.Status(dir)
		if err == nil {
			entries = enrichDiffEntriesPreviewability(dir, entries)
		}
		applyStatus(entries, err)
		return
	}
	gitSvc := a.deps.Git
	go func() {
		entries, err := gitSvc.Status(dir)
		if err == nil {
			entries = enrichDiffEntriesPreviewability(dir, entries)
		}
		ds.dispatchUI(a, func() {
			if seq != ds.diffStatusSeq || (stillActive != nil && !stillActive(dir)) {
				return
			}
			applyStatus(entries, err)
		})
	}()
}

func (ds *workspaceDiffState) loadFileDiffWithStatus(a *App, dir, relPath, status string, stillActive func(string) bool) {
	if a.deps.Git == nil || dir == "" || relPath == "" {
		return
	}
	if status == "" {
		for _, e := range ds.diffEntries {
			if e.Path == relPath {
				status = e.Status
				break
			}
		}
	}
	ds.diffFileSeq++
	seq := ds.diffFileSeq
	ds.diffActivePath = relPath

	applyDiff := func(p fileDiffPayload) {
		ds.diffLoading = false
		if p.err != nil {
			ds.diffErr = p.err.Error()
			ds.setActiveDiffData(relPath, "", "", "", false, nil)
			return
		}
		ds.diffErr = ""
		ds.setActiveDiffData(relPath, p.raw, p.oldText, p.newText, p.isBinary, p.parsed)
	}

	compute := func() fileDiffPayload {
		if codediff.IsKnownUnpreviewableExt(relPath) {
			return fileDiffPayload{isBinary: true}
		}
		raw, err := a.deps.Git.Diff(dir, relPath)
		if err != nil {
			return fileDiffPayload{err: err}
		}
		pd := codediff.ParseUnifiedDiff(relPath, raw, codediff.DefaultMaxDiffLines, codediff.DefaultMaxLineRunes)
		oldText, newText, isBin, _ := codediff.LoadFileDiffContents(context.Background(), dir, codediff.ScopeWorkingTree, "", "", relPath, status, nil, nil)
		if pd != nil && pd.Binary {
			isBin = true
			oldText = ""
			newText = ""
		}
		return fileDiffPayload{
			parsed:   pd,
			raw:      raw,
			oldText:  oldText,
			newText:  newText,
			isBinary: isBin,
		}
	}

	if !ds.runAsync(a) {
		applyDiff(compute())
		return
	}
	ds.diffLoading = true
	go func() {
		p := compute()
		ds.dispatchUI(a, func() {
			if seq != ds.diffFileSeq || ds.diffActivePath != relPath || (stillActive != nil && !stillActive(dir)) {
				return
			}
			applyDiff(p)
		})
	}()
}

func (ds *workspaceDiffState) activeEntryStatus() string {
	for _, e := range ds.diffEntries {
		if e.Path == ds.diffActivePath {
			return e.Status
		}
	}
	return ""
}

func (ds *workspaceDiffState) revertDiffHunk(a *App, dir string, act *editor.DiffHunkActions, stillActive func(string) bool) {
	if act == nil || dir == "" || ds.diffActivePath == "" || ds.diffState.New == nil {
		return
	}
	act.Revert()
	var buf bytes.Buffer
	_, _ = ds.diffState.New.WriteTo(&buf)
	reverted := buf.Bytes()

	status := ds.activeEntryStatus()
	if err := codediff.WriteRevertedFile(context.Background(), dir, ds.diffActivePath, status, reverted); err != nil {
		if a != nil {
			a.Notify("撤销失败：" + err.Error())
		}
		return
	}

	ds.diffNewText = string(reverted)
	ds.ensureCache().Clear()
	ds.invalidateDiffCheck()
	if a != nil {
		a.Notify("已撤销该变更块")
	}
	ds.loadDiff(a, dir, stillActive)
}

func (ds *workspaceDiffState) toggle(a *App, files *workspaceFilesState, dir string, stillActive func(string) bool) {
	if !ds.allowNonGit && a.deps.Git != nil && (dir == "" || ds.diffNotGit) {
		return
	}
	if dir == "" && ds.allowNonGit {
		return
	}
	if files != nil && files.selectedPath != "" {
		files.closePreview()
		if ds.showDiff {
			ds.showDiff = false
			return
		}
		ds.showDiff = true
		if dir != "" {
			ds.loadDiff(a, dir, stillActive)
		}
		return
	}
	ds.showDiff = !ds.showDiff
	if ds.showDiff && dir != "" {
		ds.loadDiff(a, dir, stillActive)
	}
}

func (ds *workspaceDiffState) topbarControlMeta(dir string, hasGitSvc bool) (disabled bool, tooltip string) {
	if ds.allowNonGit {
		if dir == "" {
			return true, "请先选择工作区"
		}
		if ds.diffNotGit {
			return false, "文件变更（非 Git 目录）"
		}
		return false, "文件变更"
	}
	if hasGitSvc && (dir == "" || ds.diffNotGit) {
		return true, nonGitDirTooltip
	}
	return false, "变更"
}

func (ds *workspaceDiffState) renderTopbarButton(
	a *App,
	c *ui.Context,
	pal cds.Palette,
	dir string,
	stillActive func(string) bool,
	onToggle func(),
) {
	ds.ensureStatus(a, dir, stillActive)
	disabled, tooltip := ds.topbarControlMeta(dir, a.deps.Git != nil)
	active := !disabled && ds.showDiff

	b := ui.ButtonBase(c).
		Size(cds.ButtonHeightSM, cds.ButtonHeightSM).
		Radius(cds.RadiusBtnSM).
		Shrink(0).
		Checked(active).
		Disabled(disabled).
		Label("变更").
		Tooltip(tooltip)

	hovered := b.Hovered() && !b.IsDisabled()
	pressed := b.Pressed() && !b.IsDisabled()
	bg := ui.Transparent
	border := ui.Transparent
	fg := pal.TextSecondary
	if disabled {
		fg = pal.TextMuted.Alpha(0.55)
	} else if active {
		bg, border, fg = cds.ActiveToggleColors(pal)
	} else if pressed {
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	} else if hovered {
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
	}
	cds.InteractiveCursor(b)
	b.Background(bg).Border(1, border).Transition(cds.ColorTransition(c))

	b.Children(func() {
		wrap := ui.Box(c).Fill().Center().Children(func() {
			cds.IconView(c, "diff", cds.IconSizeMD, fg)
		})
		cds.ApplyPressVisual(c, wrap, pressed)
		if !disabled && len(ds.diffEntries) > 0 {
			dotColor := pal.Brand
			ui.Box(c).Absolute().Right(4).Top(4).Size(6, 6).Radius(3).Background(dotColor)
		}
	})
	if b.Clicked() && onToggle != nil {
		onToggle()
	}
}

func (ds *workspaceDiffState) effectiveLayout(availMainWidth float32) editor.DiffLayout {
	if ds.diffLayoutManual {
		return ds.diffManualLayout
	}
	if availMainWidth > 0 && availMainWidth < diffNarrowThresholdDIP {
		return editor.DiffUnified
	}
	// Purely added (untracked/new) or purely deleted files waste half the viewport
	// as diagonal hatching in split mode; default them to unified unless toggled.
	if (ds.diffOldText == "" && ds.diffNewText != "") || (ds.diffNewText == "" && ds.diffOldText != "") {
		return editor.DiffUnified
	}
	return editor.DiffSplit
}

func diffAddedColor(pal cds.Palette) ui.Color {
	if pal.Dark {
		return ui.Hex("#52b788")
	}
	return ui.Hex("#1f7a4c")
}

func diffDeletedColor(pal cds.Palette) ui.Color {
	if pal.Dark {
		return ui.Hex("#e07a7a")
	}
	return ui.Hex("#b83a3a")
}

func diffSplitPath(relPath string) (base, relDir string) {
	base = filepath.Base(relPath)
	d := filepath.ToSlash(filepath.Dir(relPath))
	if d == "." || d == "/" {
		return base, ""
	}
	return base, d
}

func (ds *workspaceDiffState) cachedEditorTheme(pal cds.Palette, uiTheme *ui.Theme, accentHex string) *editor.Theme {
	if ds.diffThemeValid && ds.diffThemeDark == pal.Dark && ds.diffThemeAccent == accentHex && ds.diffTheme != nil {
		return ds.diffTheme
	}
	th := cdsDiffEditorTheme(pal, uiTheme)
	ds.diffThemeValid = true
	ds.diffThemeDark = pal.Dark
	ds.diffThemeAccent = accentHex
	ds.diffTheme = th
	return th
}

func (ds *workspaceDiffState) cachedSeparatorFn(pal cds.Palette, accentHex string) func(c *ui.Context, sep ui.Element, s *editor.DiffSeparator) {
	if ds.diffSepValid && ds.diffSepDark == pal.Dark && ds.diffSepAccent == accentHex && ds.diffSepFn != nil {
		return ds.diffSepFn
	}
	fn := renderCDSDiffSeparator(pal)
	ds.diffSepValid = true
	ds.diffSepDark = pal.Dark
	ds.diffSepAccent = accentHex
	ds.diffSepFn = fn
	return fn
}

func (ds *workspaceDiffState) cachedHunkCount() int {
	if !ds.diffHasPatch || ds.diffState.Old == nil || ds.diffState.New == nil {
		ds.diffHunkCountValid = false
		ds.diffHunkCount = 0
		return 0
	}
	oldBuf := ds.diffState.Old
	newBuf := ds.diffState.New
	oldVer := oldBuf.Version()
	newVer := newBuf.Version()
	if ds.diffHunkCountValid &&
		ds.diffHunkOldBuf == oldBuf &&
		ds.diffHunkNewBuf == newBuf &&
		ds.diffHunkOldVer == oldVer &&
		ds.diffHunkNewVer == newVer {
		return ds.diffHunkCount
	}
	count := len(ds.diffState.Hunks())
	ds.diffHunkCountValid = true
	ds.diffHunkOldBuf = oldBuf
	ds.diffHunkNewBuf = newBuf
	ds.diffHunkOldVer = oldVer
	ds.diffHunkNewVer = newVer
	ds.diffHunkCount = count
	return count
}

func cdsDiffEditorTheme(pal cds.Palette, uiTheme *ui.Theme) *editor.Theme {
	th := editor.DefaultTheme(uiTheme)
	th.Background = pal.SheetBg
	th.Added = diffAddedColor(pal)
	th.Deleted = diffDeletedColor(pal)
	th.Modified = pal.Brand
	th.Text = pal.TextPrimary
	th.LineNumber = pal.TextMuted.Alpha(0.72)
	th.ActiveLineNumber = pal.TextPrimary
	th.Cursor = pal.Brand
	if pal.Dark {
		th.ActiveLine = ui.RGBA(255, 255, 255, 0.035)
		th.Selection = pal.Brand.Alpha(0.24)
		th.InactiveSelection = pal.Brand.Alpha(0.14)
		th.Tokens[editor.TokenKeyword].Color = ui.Hex("#e08b6e")
		th.Tokens[editor.TokenOperator].Color = ui.Hex("#d4a373")
		th.Tokens[editor.TokenType].Color = ui.Hex("#e5b567")
		th.Tokens[editor.TokenFunction].Color = ui.Hex("#93c5fd")
		th.Tokens[editor.TokenString].Color = ui.Hex("#86efac")
		th.Tokens[editor.TokenNumber].Color = ui.Hex("#c4b5fd")
		th.Tokens[editor.TokenComment].Color = pal.TextMuted.Alpha(0.85)
		th.Tokens[editor.TokenProperty].Color = ui.Hex("#cbd5e1")
	} else {
		th.ActiveLine = pal.SurfaceHover.Alpha(0.65)
		th.Selection = pal.Brand.Alpha(0.18)
		th.InactiveSelection = pal.Brand.Alpha(0.10)
		th.Tokens[editor.TokenKeyword].Color = ui.Hex("#a64b2a")
		th.Tokens[editor.TokenOperator].Color = ui.Hex("#8c4a2f")
		th.Tokens[editor.TokenType].Color = ui.Hex("#9a5b13")
		th.Tokens[editor.TokenFunction].Color = ui.Hex("#1d4ed8")
		th.Tokens[editor.TokenString].Color = ui.Hex("#15803d")
		th.Tokens[editor.TokenNumber].Color = ui.Hex("#6d28d9")
		th.Tokens[editor.TokenComment].Color = pal.TextMuted
		th.Tokens[editor.TokenProperty].Color = ui.Hex("#334155")
	}
	return th
}

func renderCDSDiffSeparator(pal cds.Palette) func(c *ui.Context, sep ui.Element, s *editor.DiffSeparator) {
	return func(c *ui.Context, sep ui.Element, s *editor.DiffSeparator) {
		sep.Padding(3, 8)
		sep.Children(func() {
			bar := ui.Row(c).
				Grow(1).
				AlignSelf(ui.Stretch).
				AlignItems(ui.Center).
				Gap(cds.Space1).
				Padding(0, cds.Space2).
				Radius(cds.RadiusBtn).
				Background(pal.Surface1)
			bar.Children(func() {
				if s.Lines == 0 {
					ui.Text(c, s.Header).
						Font(cds.FontMono).
						FontSize(cds.TextBadge).
						TextColor(pal.TextMuted).
						SingleLine().
						Shrink(1)
					return
				}
				expand := func(fn func()) {
					if c.Modifiers()&ui.Shift != 0 {
						fn = s.ExpandAll
					}
					fn()
				}
				iconAct := func(icon, tip string, fn func()) {
					if cds.IconButtonSized(c, pal, icon, tip, cds.ButtonHeightXS, false).Clicked() {
						expand(fn)
					}
				}
				switch {
				case s.First:
					iconAct("chevron-up", "向上展开", s.ExpandUp)
				case s.Last:
					iconAct("chevron-down", "向下展开", s.ExpandDown)
				case s.Lines <= s.Step:
					iconAct("unfold", "展开全部", s.ExpandAll)
				default:
					iconAct("chevron-down", "向下展开", s.ExpandDown)
					iconAct("chevron-up", "向上展开", s.ExpandUp)
				}
				allBtn := ui.ButtonBase(c).
					Key("expand-all").
					Height(cds.ButtonHeightXS).
					Padding(0, cds.Space2).
					Radius(cds.RadiusBtnXS).
					Center().
					Label(fmt.Sprintf("展开 %d 行未变更", s.Lines))
				cds.InteractiveCursor(allBtn)
				if allBtn.Hovered() {
					allBtn.Background(pal.SurfaceHover)
				}
				allBtn.Children(func() {
					ui.Text(c, fmt.Sprintf("展开 %d 行未变更", s.Lines)).
						FontSize(cds.TextBadge).
						TextColor(pal.TextMuted).
						SingleLine()
				})
				if allBtn.Clicked() {
					s.ExpandAll()
				}
			})
		})
	}
}

func (ds *workspaceDiffState) renderMainPane(
	a *App,
	c *ui.Context,
	pal cds.Palette,
	files *workspaceFilesState,
	dir string,
	emptyDirMsg string,
	minWidth float32,
	availMainWidth float32,
	stillActive func(string) bool,
) {
	if files != nil && files.selectedPath != "" && files.projectDir != dir {
		files.closePreview()
	}
	if files != nil && files.selectedPath != "" {
		baseName, relDir := diffSplitPath(files.selectedPath)
		previewRoot := ui.Column(c).
			Key("main-file-preview").
			Fill().
			MinWidth(minWidth).
			MinHeight(0).
			Padding(cds.Space2).
			Gap(cds.Space2).
			Background(pal.SheetBg).
			Label("文件预览")
		cds.ApplyEnter(c, previewRoot, cds.MotionView)
		previewRoot.Children(func() {
			ui.Row(c).
				FillWidth().
				Height(cds.WorkspaceTabHeight).
				Shrink(0).
				Padding(0, cds.Space3).
				Gap(cds.Space2).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Radius(cds.RadiusPanel).
				Background(pal.Surface1).
				Children(func() {
					ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2).Clip().Tooltip(files.selectedPath).Children(func() {
						cds.FileTreeIcon(c, pal, baseName, false, false, cds.IconSizeMD)
						ui.Text(c, baseName).
							FontSize(cds.TextCaption).
							FontWeight(cds.WeightSemibold).
							TextColor(pal.TextPrimary).
							SingleLine().
							Shrink(0).
							Label("文件 · " + baseName)
						if relDir != "" {
							ui.Text(c, relDir).
								Font(cds.FontMono).
								FontSize(cds.TextBadge).
								TextColor(pal.TextMuted).
								SingleLine().
								MinWidth(0).
								Grow(1)
						}
					})
					if !files.previewLoading && files.previewErr == "" && (a.workspace != cds.WorkspaceCode || a.activeCodeTask() != nil) {
						if selection := files.previewEditor.Selection(); selection.Anchor != selection.Head {
							if cds.IconButtonSized(c, pal, "quote", "引用所选文件文本", cds.ButtonHeightXS, false).KeepFocus().Clicked() {
								a.quotePassage(c, files.previewEditor.SelectedText())
								files.closePreview()
								ds.showDiff = false
							}
						}
					}
					if cds.IconButtonSized(c, pal, "close", "关闭预览", cds.ButtonHeightXS, false).Clicked() {
						files.closePreview()
						ds.showDiff = false
					}
				})
			accentHex := cds.DefaultAccentHex
			if a != nil {
				accentHex = a.accentColorHex()
			}
			files.previewEditor.Theme = ds.cachedEditorTheme(pal, c.Theme(), accentHex)
			ui.Column(c).
				FillWidth().
				Grow(1).
				MinWidth(0).
				MinHeight(0).
				Radius(cds.RadiusPanel).
				Border(1, pal.SheetBorder).
				Background(pal.SheetBg).
				Clip().
				Children(func() {
					files.renderPreviewBody(c, pal)
				})
		})
		return
	}

	addColor := diffAddedColor(pal)
	delColor := diffDeletedColor(pal)

	diffRoot := ui.Column(c).
		Key("main-diff-view").
		Fill().
		MinWidth(minWidth).
		MinHeight(0).
		Padding(cds.Space2).
		Gap(cds.Space2).
		Background(pal.SheetBg).
		Label("变更视图")
	cds.ApplyEnter(c, diffRoot, cds.MotionView)
	diffRoot.Children(func() {
		if dir == "" {
			ui.Column(c).Fill().Center().Padding(cds.Space4).Children(func() {
				ui.Text(c, emptyDirMsg).FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			})
			return
		}
		if (ds.diffProject != dir || (len(ds.diffEntries) > 0 && ds.diffActivePath == "")) && !ds.diffLoading && !ds.diffChecking {
			ds.loadDiff(a, dir, stillActive)
		}

		// Fallback for synthetic raw patches injected directly in tests.
		if ds.diffRaw != "" && (ds.diffParsed == nil || ds.diffParsedRaw != ds.diffRaw || (ds.diffState.Old == nil && ds.diffState.New == nil && !ds.diffIsBinary)) {
			pd := ds.diffParsed
			if pd == nil || ds.diffParsedRaw != ds.diffRaw {
				pd = codediff.ParseUnifiedDiff(ds.diffActivePath, ds.diffRaw, codediff.DefaultMaxDiffLines, codediff.DefaultMaxLineRunes)
			}
			ds.setActiveDiffData(ds.diffActivePath, ds.diffRaw, ds.diffOldText, ds.diffNewText, pd.Binary, pd)
		}

		accentHex := cds.DefaultAccentHex
		if a != nil {
			accentHex = a.accentColorHex()
		}
		layout := ds.effectiveLayout(availMainWidth)
		canRevert := !ds.diffIsBinary && ds.diffScope != codediff.ScopeTaskBaseline && ds.diffState.Old != nil && ds.diffState.New != nil
		ds.diffState.Layout = layout
		ds.diffState.Inline = editor.DiffInlineWord
		ds.diffState.Indicators = editor.DiffClassic
		ds.diffState.NoScrollbarMarks = true
		ds.diffState.ContextLines = 3
		ds.diffState.ExpandUnchanged = ds.diffExpandAll
		ds.diffState.Font = ui.Font{Family: cds.FontMono, Size: cds.TextCode}
		ds.diffState.LineHeight = diffLineHeightRatio
		ds.diffState.Theme = ds.cachedEditorTheme(pal, c.Theme(), accentHex)
		ds.diffState.RenderSeparator = ds.cachedSeparatorFn(pal, accentHex)
		ds.diffState.HunkActions = canRevert
		if canRevert {
			ds.diffState.RenderHunkActions = func(ctx *ui.Context, bar ui.Element, act *editor.DiffHunkActions) {
				bar.Row().Gap(cds.Space1).Padding(2, cds.Space1).Radius(cds.RadiusBtnSM).Background(pal.Surface2).Shadow(0, 2, 6, 0, pal.ShadowSM)
				bar.Children(func() {
					btn := cds.IconButtonSized(ctx, pal, "undo", "撤销此变更块", cds.ButtonHeightXS, false).
						Key(fmt.Sprintf("revert-hunk-%d", act.Index))
					if btn.Clicked() {
						ds.revertDiffHunk(a, dir, act, stillActive)
					}
				})
			}
		} else {
			ds.diffState.RenderHunkActions = nil
		}

		hunkCount := ds.cachedHunkCount()
		if hunkCount > 0 && (ds.diffHunkIdx < 0 || ds.diffHunkIdx >= hunkCount) {
			ds.diffHunkIdx = 0
		}

		layoutIcon, layoutLabel := "unified", "切换单栏"
		if layout == editor.DiffUnified {
			layoutIcon, layoutLabel = "split", "切换分栏"
		}

		previewableEntries, hiddenEntries := partitionDiffEntries(ds.diffEntries, ds.diffFileStats)
		showFileTreeToggle := len(previewableEntries) > 1 || len(hiddenEntries) > 0

		ui.Row(c).
			FillWidth().
			Shrink(0).
			Height(40).
			Padding(0, cds.Space3).
			Gap(cds.Space2).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Radius(cds.RadiusPanel).
			Background(pal.Surface1).
			Children(func() {
				bannerPath := ds.diffActivePath
				if bannerPath == "" {
					if len(previewableEntries) > 0 {
						bannerPath = previewableEntries[0].Path
					} else if len(ds.diffEntries) > 0 {
						bannerPath = ds.diffEntries[0].Path
					}
				}
				bannerTitle := ""
				bannerDir := ""
				if bannerPath != "" {
					bannerTitle, bannerDir = diffSplitPath(bannerPath)
				} else if ds.allowNonGit && ds.diffNotGit {
					bannerTitle = "非 Git 目录"
				} else {
					bannerTitle = "暂无变更"
				}
				titleRow := ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2).Clip()
				if bannerPath != "" {
					titleRow.Tooltip(bannerPath)
				}
				titleRow.Children(func() {
					if ds.diffActivePath != "" {
						cds.FileTreeIcon(c, pal, filepath.Base(ds.diffActivePath), false, false, cds.IconSizeMD)
					} else {
						cds.IconView(c, "file", cds.IconSizeSM, pal.TextMuted)
					}
					ui.Text(c, bannerTitle).
						FontSize(cds.TextCaption).
						FontWeight(cds.WeightSemibold).
						TextColor(pal.TextPrimary).
						SingleLine().
						Shrink(0)
					if bannerDir != "" {
						ui.Text(c, bannerDir).
							Font(cds.FontMono).
							FontSize(cds.TextBadge).
							TextColor(pal.TextMuted).
							SingleLine().
							MinWidth(0).
							Shrink(1)
					}
					addCount, delCount := 0, 0
					if st, ok := ds.diffFileStats[ds.diffActivePath]; ok {
						addCount, delCount = st.Additions, st.Deletions
					} else if ds.diffParsed != nil {
						addCount, delCount = ds.diffParsed.Additions, ds.diffParsed.Deletions
					}
					if addCount > 0 || delCount > 0 {
						ui.Row(c).
							Shrink(0).
							AlignItems(ui.Center).
							Gap(5).
							Padding(2, cds.Space2).
							Radius(cds.RadiusBtn).
							Background(pal.Surface2).
							Children(func() {
								if addCount > 0 {
									ui.Text(c, fmt.Sprintf("+%d", addCount)).
										Font(cds.FontMono).
										FontSize(cds.TextBadge).
										FontWeight(cds.WeightSemibold).
										FontFeatures("tnum").
										TextColor(addColor).
										SingleLine()
								}
								if delCount > 0 {
									ui.Text(c, fmt.Sprintf("-%d", delCount)).
										Font(cds.FontMono).
										FontSize(cds.TextBadge).
										FontWeight(cds.WeightSemibold).
										FontFeatures("tnum").
										TextColor(delColor).
										SingleLine()
								}
							})
					}
					if ds.allowNonGit && ds.diffNotGit {
						cds.Badge(c, pal, "非 Git", cds.ToneNeutral)
					}
				})

				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
					if ds.canCompareBranch(a) {
						cds.SegmentedTrack(c, pal, func() {
							for _, sc := range []struct {
								scope codediff.DiffScope
								label string
							}{
								{codediff.ScopeWorkingTree, "工作区"},
								{codediff.ScopeTaskBaseline, "分支"},
							} {
								c.Key("diff-scope-" + string(sc.scope))
								active := ds.diffScope == sc.scope || (ds.diffScope == "" && sc.scope == codediff.ScopeWorkingTree)
								if cds.SegmentedOption(c, pal, sc.label, active, false).Clicked() && ds.diffScope != sc.scope {
									ds.diffScope = sc.scope
									ds.fetchCodeDiff(a, dir, true, true, stillActive)
								}
							}
						})
					}
					if hunkCount > 0 {
						ui.Row(c).
							Shrink(0).
							AlignItems(ui.Center).
							Gap(2).
							Padding(2, cds.Space1).
							Radius(cds.RadiusBtnSM).
							Background(pal.Surface0).
							Children(func() {
								if cds.IconButtonSized(c, pal, "chevron-up", "上一处变更", cds.ButtonHeightXS, false).Clicked() {
									ds.diffHunkIdx = (ds.diffHunkIdx - 1 + hunkCount) % hunkCount
									ds.diffState.GoToHunk(ds.diffHunkIdx)
								}
								ui.Text(c, fmt.Sprintf("%d/%d", ds.diffHunkIdx+1, hunkCount)).
									Font(cds.FontMono).
									FontSize(cds.TextMicro).
									FontFeatures("tnum").
									TextColor(pal.TextMuted).
									Padding(0, cds.Space1).
									SingleLine().
									Shrink(0)
								if cds.IconButtonSized(c, pal, "chevron-down", "下一处变更", cds.ButtonHeightXS, false).Clicked() {
									ds.diffHunkIdx = (ds.diffHunkIdx + 1) % hunkCount
									ds.diffState.GoToHunk(ds.diffHunkIdx)
								}
							})
						expandIcon, expandLabel := "unfold", "展开全部"
						if ds.diffExpandAll {
							expandIcon, expandLabel = "fold", "折叠上下文"
						}
						if cds.IconButtonSized(c, pal, expandIcon, expandLabel, cds.ButtonHeightSM, ds.diffExpandAll).Clicked() {
							ds.diffExpandAll = !ds.diffExpandAll
							if ds.diffExpandAll {
								ds.diffState.ExpandAll()
							} else {
								ds.diffState.CollapseAll()
							}
						}
					}
					if showFileTreeToggle {
						treeLabel := "折叠文件列表"
						if ds.fileTreeCollapsed {
							treeLabel = "展开文件列表"
						}
						if cds.IconButtonSized(c, pal, "sidebar", treeLabel, cds.ButtonHeightSM, !ds.fileTreeCollapsed).Clicked() {
							ds.fileTreeCollapsed = !ds.fileTreeCollapsed
						}
					}
					if cds.IconButtonSized(c, pal, layoutIcon, layoutLabel, cds.ButtonHeightSM, false).Clicked() {
						ds.diffLayoutManual = true
						if layout == editor.DiffUnified {
							ds.diffManualLayout = editor.DiffSplit
						} else {
							ds.diffManualLayout = editor.DiffUnified
						}
					}
					if cds.IconButtonSized(c, pal, "refresh", "刷新变更", cds.ButtonHeightSM, ds.diffLoading).Clicked() {
						ds.loadDiff(a, dir, stillActive)
					}
					if cds.IconButtonSized(c, pal, "close", "返回对话", cds.ButtonHeightSM, false).Clicked() {
						ds.showDiff = false
					}
				})
			})

		if ds.diffLoading && len(ds.diffEntries) == 0 {
			ui.Column(c).FillWidth().Grow(1).MinHeight(0).Center().Padding(cds.Space4).Children(func() {
				ui.Text(c, "正在加载变更…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			})
			return
		}
		if ds.diffErr != "" {
			ui.Column(c).FillWidth().Grow(1).MinHeight(0).Center().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
				cds.BoundedStatusBanner(c, pal, "读取变更失败："+ds.diffErr, cds.ToneDanger, 160)
				if cds.IconButton(c, pal, "refresh", "重试", false).Shrink(0).Clicked() {
					ds.loadDiff(a, dir, stillActive)
				}
			})
			return
		}
		if len(ds.diffEntries) == 0 {
			ui.Column(c).FillWidth().Grow(1).MinHeight(0).Center().Padding(cds.Space4).Children(func() {
				ui.Text(c, "当前工作区没有未提交的变更").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			})
			return
		}

		renderViewer := func() {
			col := ui.Column(c).
				Fill().
				MinWidth(0).
				MinHeight(0).
				Radius(cds.RadiusPanel).
				Border(1, pal.SheetBorder).
				Background(pal.SheetBg).
				Clip()
			col.Children(func() {
				if ds.diffLoading && ds.diffState.Old == nil && ds.diffState.New == nil {
					ui.Column(c).Fill().Center().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
						cds.Spinner(c, pal, cds.IconSizeMD, pal.Brand)
					})
					return
				}
				if ds.diffIsBinary {
					ui.Column(c).Fill().Center().Padding(cds.Space4).Children(func() {
						ui.Text(c, "二进制文件").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
					})
					return
				}
				if ds.diffHasPatch && ds.diffState.Old != nil && ds.diffState.New != nil {
					editor.DiffView(c, &ds.diffState).Fill()
					return
				}
				if ds.diffRaw != "" {
					ds.syncDiffRawLines(ds.diffRaw)
					lines := ds.diffRawLines
					ds.diffRawList.Key = func(i int) any { return i }
					tintAlpha := float32(0.08)
					if pal.Dark {
						tintAlpha = 0.12
					}
					ui.Column(c).Fill().Padding(cds.Space2).Gap(cds.Space1).Children(func() {
						ui.Text(c, fmt.Sprintf("原始补丁视图（%d 行）", len(lines))).
							FontSize(cds.TextMicro).
							TextColor(pal.TextMuted).
							Padding(0, cds.Space2).
							Shrink(0)
						ui.List(c, &ds.diffRawList, len(lines), func(i int) {
							line := lines[i]
							prefix := ""
							body := line
							prefixColor := pal.TextMuted
							bodyColor := pal.TextPrimary
							bg := ui.Transparent
							switch {
							case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
								bodyColor = pal.TextMuted
							case strings.HasPrefix(line, "@@"):
								bodyColor = pal.TextMuted
								bg = pal.Surface1
							case strings.HasPrefix(line, "+"):
								prefix = "+"
								body = line[1:]
								prefixColor = addColor
								bg = addColor.Alpha(tintAlpha)
							case strings.HasPrefix(line, "-"):
								prefix = "-"
								body = line[1:]
								prefixColor = delColor
								bg = delColor.Alpha(tintAlpha)
							}
							ui.Row(c).
								FillWidth().
								MinHeight(20).
								Padding(1, cds.Space2).
								Background(bg).
								Children(func() {
									if prefix != "" {
										ui.Text(c, prefix).
											Font(cds.FontMono).
											FontSize(cds.TextCode).
											FontWeight(cds.WeightSemibold).
											LineHeight(diffLineHeightRatio).
											TextColor(prefixColor).
											SingleLine().
											Shrink(0)
									}
									ui.Text(c, body).
										Font(cds.FontMono).
										FontSize(cds.TextCode).
										LineHeight(diffLineHeightRatio).
										TextColor(bodyColor).
										SingleLine()
								})
						}).
							FillWidth().
							Grow(1).
							MinHeight(0)
					})
					return
				}
				ui.Column(c).Fill().Center().Padding(cds.Space4).Children(func() {
					ui.Text(c, "暂无差异").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
				})
			})
		}

		if !showFileTreeToggle || ds.fileTreeCollapsed {
			ui.Box(c).FillWidth().Grow(1).MinWidth(0).MinHeight(0).Children(renderViewer)
			return
		}

		if ds.diffFileListPct <= 0 {
			ds.diffFileListPct = diffDefaultFileListPct
		}
		ds.diffFileListPct = min(max(ds.diffFileListPct, diffMinFileListPct), diffMaxFileListPct)

		totalAdd, totalDel := 0, 0
		for _, entry := range previewableEntries {
			if st, ok := ds.diffFileStats[entry.Path]; ok {
				totalAdd += st.Additions
				totalDel += st.Deletions
			}
		}

		renderEntryRow := func(entry git.Entry, muted bool) {
			active := entry.Path == ds.diffActivePath
			baseName, relDir := diffSplitPath(entry.Path)
			btn := ui.ButtonBase(c).
				FillWidth().
				MinHeight(cds.ButtonHeightSM).
				Padding(6, cds.Space2).
				Radius(cds.RadiusBtn).
				Justify(ui.Start).
				AlignItems(ui.Center).
				Gap(cds.Space2).
				Label(entry.Path).
				Tooltip(entry.Path).
				Checked(active)
			cds.InteractiveCursor(btn)

			bg := ui.Transparent
			fg := pal.TextPrimary
			if muted {
				fg = pal.TextMuted
			}
			switch {
			case active:
				bg = pal.BrandSubtle
			case btn.Pressed():
				bg = pal.SurfacePressed
			case btn.Hovered():
				bg = pal.SurfaceHover
			}
			btn.Background(bg).Transition(cds.ColorTransition(c))
			relPath := entry.Path
			absPath := relPath
			if dir != "" && !filepath.IsAbs(relPath) {
				absPath = filepath.Join(dir, filepath.FromSlash(relPath))
			}
			btn.ContextMenu(func(m *ui.Menu) {
				if m.Item("复制相对路径").Chosen() {
					c.WriteClipboard(relPath)
					a.Notify("已复制相对路径")
				}
				if m.Item("复制绝对路径").Chosen() {
					c.WriteClipboard(absPath)
					a.Notify("已复制绝对路径")
				}
				if files != nil && dir != "" && !muted {
					m.Separator()
					if m.Item("打开文件预览").Chosen() {
						ds.showDiff = false
						files.openPreview(a, dir, relPath, stillActive)
					}
				}
			})
			btn.Children(func() {
				cds.FileTreeIcon(c, pal, baseName, false, false, cds.IconSizeMD)
				ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
					ui.Text(c, baseName).
						FontSize(cds.TextCaption).
						FontWeight(cds.WeightMedium).
						TextColor(fg).
						SingleLine().
						MinWidth(0)
					if relDir != "" {
						ui.Text(c, relDir).
							FontSize(cds.TextBadge).
							TextColor(pal.TextMuted).
							SingleLine().
							MinWidth(0)
					}
				})
				if !muted {
					if st, ok := ds.diffFileStats[entry.Path]; ok && (st.Additions > 0 || st.Deletions > 0) {
						ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(3).Children(func() {
							if st.Additions > 0 {
								ui.Text(c, fmt.Sprintf("+%d", st.Additions)).
									Font(cds.FontMono).
									FontSize(cds.TextBadge).
									FontFeatures("tnum").
									TextColor(addColor).
									SingleLine()
							}
							if st.Deletions > 0 {
								ui.Text(c, fmt.Sprintf("-%d", st.Deletions)).
									Font(cds.FontMono).
									FontSize(cds.TextBadge).
									FontFeatures("tnum").
									TextColor(delColor).
									SingleLine()
							}
						})
					}
				}
				letter, letterColor, statusLabel := diffStatusBadge(pal, entry.Status)
				ui.Box(c).
					Size(18, 18).
					Radius(cds.RadiusBtnXS).
					Background(letterColor.Alpha(0.14)).
					Center().
					Shrink(0).
					Tooltip(statusLabel).
					Children(func() {
						ui.Text(c, letter).
							Font(cds.FontMono).
							FontSize(cds.TextBadge).
							FontWeight(cds.WeightSemibold).
							TextColor(letterColor).
							SingleLine()
					})
			})
			if btn.Clicked() {
				if ds.enableCodeADE {
					ds.selectCodeDiffFile(a, dir, entry.Path, entry.Status, stillActive)
				} else {
					ds.loadFileDiffWithStatus(a, dir, entry.Path, entry.Status, stillActive)
				}
			}
		}

		renderFileListCard := func() {
			entries := previewableEntries
			ds.diffFileList.Key = func(i int) any {
				if i >= 0 && i < len(entries) {
					return entries[i].Path
				}
				return i
			}
			ui.Column(c).
				Fill().
				MinWidth(0).
				MinHeight(0).
				Radius(cds.RadiusPanel).
				Background(pal.Surface1).
				Clip().
				Children(func() {
					ui.Row(c).
						FillWidth().
						Height(cds.ButtonHeightMD).
						Shrink(0).
						Padding(0, cds.Space3).
						Gap(cds.Space2).
						AlignItems(ui.Center).
						Justify(ui.SpaceBetween).
						Children(func() {
							ui.Text(c, fmt.Sprintf("变更 · %d", len(entries))).
								FontSize(cds.TextMicro).
								FontWeight(cds.WeightSemibold).
								TextColor(pal.TextSecondary).
								SingleLine()
							if totalAdd > 0 || totalDel > 0 {
								ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
									if totalAdd > 0 {
										ui.Text(c, fmt.Sprintf("+%d", totalAdd)).
											Font(cds.FontMono).
											FontSize(cds.TextBadge).
											FontWeight(cds.WeightMedium).
											FontFeatures("tnum").
											TextColor(addColor).
											SingleLine()
									}
									if totalDel > 0 {
										ui.Text(c, fmt.Sprintf("-%d", totalDel)).
											Font(cds.FontMono).
											FontSize(cds.TextBadge).
											FontWeight(cds.WeightMedium).
											FontFeatures("tnum").
											TextColor(delColor).
											SingleLine()
									}
								})
							}
						})
					if len(entries) == 0 {
						ui.Column(c).FillWidth().Grow(1).MinHeight(0).Center().Padding(cds.Space3).Children(func() {
							ui.Text(c, "无可预览的文本变更").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
						})
					} else {
						ui.List(c, &ds.diffFileList, len(entries), func(i int) {
							renderEntryRow(entries[i], false)
						}).
							FillWidth().
							Grow(1).
							MinHeight(0).
							Padding(cds.Space1, cds.Space2, cds.Space2, cds.Space2)
					}
					if len(hiddenEntries) > 0 {
						cds.Divider(c, pal)
						footerLabel := fmt.Sprintf("已隐藏 %d 个不可预览文件", len(hiddenEntries))
						toggle := ui.ButtonBase(c).
							FillWidth().
							Height(cds.ButtonHeightSM).
							Padding(0, cds.Space3).
							Gap(6).
							AlignItems(ui.Center).
							Justify(ui.Start).
							Shrink(0).
							Label(footerLabel).
							Expanded(ds.showHiddenDiffFiles)
						cds.InteractiveCursor(toggle)
						if toggle.Pressed() {
							toggle.Background(pal.SurfacePressed)
						} else if toggle.Hovered() {
							toggle.Background(pal.SurfaceHover)
						}
						toggle.Children(func() {
							chev := "chevron-right"
							if ds.showHiddenDiffFiles {
								chev = "chevron-down"
							}
							cds.IconView(c, chev, cds.IconSizeXS, pal.TextMuted)
							ui.Text(c, footerLabel).
								FontSize(cds.TextMicro).
								TextColor(pal.TextMuted).
								SingleLine().
								MinWidth(0).
								Shrink(1)
						})
						if toggle.Clicked() {
							ds.showHiddenDiffFiles = !ds.showHiddenDiffFiles
						}
						if ds.showHiddenDiffFiles {
							ui.Scroll(c).
								FillWidth().
								MaxHeight(160).
								Shrink(0).
								Padding(0, cds.Space2, cds.Space2, cds.Space2).
								Gap(2).
								Children(func() {
									for _, entry := range hiddenEntries {
										c.Key("hidden:" + entry.Path)
										renderEntryRow(entry, true)
									}
								})
						}
					}
				})
		}

		ui.Box(c).FillWidth().Grow(1).MinHeight(0).MinWidth(0).Children(func() {
			cds.FloatingSplit(c, pal, &ds.diffFileListPct, false, renderFileListCard, renderViewer)
			ds.diffFileListPct = min(max(ds.diffFileListPct, diffMinFileListPct), diffMaxFileListPct)
		})
	})
}

func diffStatusBadge(pal cds.Palette, status string) (letter string, color ui.Color, label string) {
	addCol := diffAddedColor(pal)
	delCol := diffDeletedColor(pal)
	switch {
	case strings.Contains(status, "U") || status == "AA" || status == "DD":
		return "U", delCol, "合并冲突"
	case status == "??":
		return "?", addCol, "未跟踪"
	case strings.Contains(status, "A"):
		return "A", addCol, "新增文件"
	case strings.Contains(status, "D"):
		return "D", delCol, "已删除"
	case strings.Contains(status, "R"):
		return "R", pal.Brand, "已重命名"
	case strings.Contains(status, "C"):
		return "C", pal.Brand, "已复制"
	default:
		return "M", pal.Warning, "已修改"
	}
}
