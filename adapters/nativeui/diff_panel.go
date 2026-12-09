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
	diffLineHeightRatio    = float32(1.6) // multiplier of font size (13 * 1.6 = 21 DIPs/line)
	nonGitDirTooltip       = "非 git 目录"
	diffDebounceWindow     = 250 * time.Millisecond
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
	diffHasPatch      bool
	diffOldText       string
	diffNewText       string
	diffIsBinary      bool
	diffExpandAll     bool
	diffHunkIdx       int
	diffState         editor.DiffState
	diffLayoutManual  bool
	diffManualLayout  editor.DiffLayout
	fileTreeCollapsed bool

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
	ds.diffHasPatch = false
	ds.diffOldText = ""
	ds.diffNewText = ""
	ds.diffIsBinary = false
	ds.diffHunkIdx = 0
	ds.diffState = editor.DiffState{}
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
}

func (ds *workspaceDiffState) setActiveDiffData(relPath, raw, oldText, newText string, isBinary bool, pd *codediff.ParsedDiff) {
	changedPath := ds.diffActivePath != relPath
	ds.diffActivePath = relPath
	ds.diffRaw = raw
	ds.diffOldText = oldText
	ds.diffNewText = newText
	ds.diffIsBinary = isBinary
	ds.diffParsed = pd
	ds.diffParsedRaw = raw
	if changedPath {
		ds.diffHunkIdx = 0
	}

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
		for _, f := range sum.Files {
			if f.Path == wantPath {
				chosen = f
				break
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
			entries = append(entries, git.Entry{Path: f.Path, Status: f.Status})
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
		fc, okC := cache.GetContents(dir, scope, baseCommit, ds.diffFingerprint, relPath)
		if !okC {
			oldText, newText, isBin, _ := codediff.LoadFileDiffContents(context.Background(), dir, scope, baseCommit, ds.diffFingerprint, relPath, status, ds.activePlainBaseline(a), cache)
			fc = codediff.FileContents{OldText: oldText, NewText: newText, IsBinary: isBin}
		}
		ds.diffFileSeq++
		ds.diffLoading = false
		ds.diffErr = ""
		ds.setActiveDiffData(relPath, raw, fc.OldText, fc.NewText, fc.IsBinary || pd.Binary, pd)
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
		for _, e := range entries {
			if e.Path == ds.diffActivePath {
				chosen = e
				break
			}
		}
		ds.loadFileDiffWithStatus(a, dir, chosen.Path, chosen.Status, stillActive)
	}

	if !ds.runAsync(a) {
		entries, err := a.deps.Git.Status(dir)
		applyStatus(entries, err)
		return
	}
	gitSvc := a.deps.Git
	go func() {
		entries, err := gitSvc.Status(dir)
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
		raw, err := a.deps.Git.Diff(dir, relPath)
		if err != nil {
			return fileDiffPayload{err: err}
		}
		pd := codediff.ParseUnifiedDiff(relPath, raw, codediff.DefaultMaxDiffLines, codediff.DefaultMaxLineRunes)
		oldText, newText, isBin, _ := codediff.LoadFileDiffContents(context.Background(), dir, codediff.ScopeWorkingTree, "", "", relPath, status, nil, nil)
		if pd != nil && pd.Binary {
			isBin = true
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

func cdsDiffEditorTheme(pal cds.Palette, uiTheme *ui.Theme) *editor.Theme {
	th := editor.DefaultTheme(uiTheme)
	if pal.Dark {
		th.Background = pal.Surface1
		th.Text = pal.TextPrimary
		th.LineNumber = pal.TextMuted.Alpha(0.72)
		th.ActiveLineNumber = pal.TextPrimary
		th.ActiveLine = ui.RGBA(255, 255, 255, 0.035)
		th.Selection = pal.Brand.Alpha(0.24)
		th.InactiveSelection = pal.Brand.Alpha(0.14)
		th.Cursor = pal.Brand
		th.Added = ui.Hex("#34d399")
		th.Deleted = ui.Hex("#f87171")
		th.Modified = pal.Brand
		th.Tokens[editor.TokenKeyword].Color = ui.Hex("#e08b6e")
		th.Tokens[editor.TokenOperator].Color = ui.Hex("#d4a373")
		th.Tokens[editor.TokenType].Color = ui.Hex("#e5b567")
		th.Tokens[editor.TokenFunction].Color = ui.Hex("#93c5fd")
		th.Tokens[editor.TokenString].Color = ui.Hex("#86efac")
		th.Tokens[editor.TokenNumber].Color = ui.Hex("#c4b5fd")
		th.Tokens[editor.TokenComment].Color = pal.TextMuted.Alpha(0.85)
		th.Tokens[editor.TokenProperty].Color = ui.Hex("#cbd5e1")
	} else {
		th.Background = pal.Surface2
		th.Text = pal.TextPrimary
		th.LineNumber = pal.TextMuted.Alpha(0.72)
		th.ActiveLineNumber = pal.TextPrimary
		th.ActiveLine = pal.SurfaceHover.Alpha(0.65)
		th.Selection = pal.Brand.Alpha(0.18)
		th.InactiveSelection = pal.Brand.Alpha(0.10)
		th.Cursor = pal.Brand
		th.Added = ui.Hex("#16a34a")
		th.Deleted = ui.Hex("#dc2626")
		th.Modified = pal.Brand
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
				Gap(6).
				Padding(0, 8).
				Radius(cds.RadiusBtnXS).
				Background(pal.Surface1).
				Border(1, pal.Border)
			bar.Children(func() {
				if s.Lines == 0 {
					ui.Text(c, s.Header).
						Font(cds.FontMono).
						FontSize(11).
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
					if cds.IconButtonSized(c, pal, icon, tip, 20, false).Clicked() {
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
					Padding(2, 6).
					Radius(4).
					Label(fmt.Sprintf("展开 %d 行未变更", s.Lines))
				if allBtn.Hovered() {
					allBtn.Background(pal.SurfaceHover)
				}
				allBtn.Children(func() {
					ui.Text(c, fmt.Sprintf("展开 %d 行未变更", s.Lines)).
						FontSize(11).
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
		previewRoot := ui.Column(c).
			Key("main-file-preview").
			Fill().
			MinWidth(minWidth).
			MinHeight(0).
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
					Background(pal.Surface1).
					Children(func() {
						ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2).Clip().Children(func() {
							cds.FileTreeIcon(c, pal, filepath.Base(files.selectedPath), false, false, cds.IconSizeMD)
							ui.Text(c, "文件 · "+files.selectedPath).
								Font(cds.FontMono).
								FontSize(cds.TextCaption).
								FontWeight(600).
								TextColor(pal.TextPrimary).
								SingleLine().
								MinWidth(0).
								Grow(1)
						})
						if !files.previewLoading && files.previewErr == "" && (a.workspace != cds.WorkspaceCode || a.activeCodeTask() != nil) {
							if selection := files.previewEditor.Selection(); selection.Anchor != selection.Head {
								if cds.IconButton(c, pal, "quote", "引用所选文件文本", false).KeepFocus().Clicked() {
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
				cds.Divider(c, pal)
				files.renderPreviewBody(c, pal)
			})
		return
	}

	diffRoot := ui.Column(c).
		Key("main-diff-view").
		Fill().
		MinWidth(minWidth).
		MinHeight(0).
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

			layout := ds.effectiveLayout(availMainWidth)
			canRevert := !ds.diffIsBinary && ds.diffScope != codediff.ScopeTaskBaseline && ds.diffState.Old != nil && ds.diffState.New != nil
			ds.diffState.Layout = layout
			ds.diffState.Inline = editor.DiffInlineWord
			ds.diffState.Indicators = editor.DiffBars
			ds.diffState.ContextLines = 3
			ds.diffState.ExpandUnchanged = ds.diffExpandAll
			ds.diffState.Font = ui.Font{Family: cds.FontMono, Size: cds.TextCaption}
			ds.diffState.LineHeight = diffLineHeightRatio
			ds.diffState.Theme = cdsDiffEditorTheme(pal, c.Theme())
			ds.diffState.RenderSeparator = renderCDSDiffSeparator(pal)
			ds.diffState.HunkActions = canRevert
			if canRevert {
				ds.diffState.RenderHunkActions = func(ctx *ui.Context, bar ui.Element, act *editor.DiffHunkActions) {
					bar.Row().Gap(4).Padding(2, 4).Radius(cds.RadiusBtnXS).Background(pal.Surface2).Border(1, pal.Border).Shadow(0, 2, 6, 0, pal.ShadowSM)
					bar.Children(func() {
						btn := cds.IconButtonSized(ctx, pal, "undo", "撤销此变更块", 22, false).
							Key(fmt.Sprintf("revert-hunk-%d", act.Index))
						if btn.Clicked() {
							ds.revertDiffHunk(a, dir, act, stillActive)
						}
					})
				}
			} else {
				ds.diffState.RenderHunkActions = nil
			}

			var hunks []editor.DiffHunk
			if ds.diffHasPatch && ds.diffState.Old != nil && ds.diffState.New != nil {
				hunks = ds.diffState.Hunks()
				if len(hunks) > 0 && (ds.diffHunkIdx < 0 || ds.diffHunkIdx >= len(hunks)) {
					ds.diffHunkIdx = 0
				}
			}

			layoutIcon, layoutLabel := "unified", "切换单栏"
			if layout == editor.DiffUnified {
				layoutIcon, layoutLabel = "split", "切换分栏"
			}

			ui.Row(c).
				FillWidth().
				Shrink(0).
				Height(40).
				Padding(0, cds.Space3).
				Gap(cds.Space2).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Background(pal.Surface1).
				Children(func() {
					banner := ds.diffActivePath
					if banner == "" && len(ds.diffEntries) > 0 {
						banner = ds.diffEntries[0].Path
					}
					if banner == "" {
						if ds.allowNonGit && ds.diffNotGit {
							banner = "非 Git 目录"
						} else {
							banner = "暂无变更"
						}
					}
					ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2).Clip().Children(func() {
						if ds.diffActivePath != "" {
							cds.FileTreeIcon(c, pal, filepath.Base(ds.diffActivePath), false, false, cds.IconSizeMD)
						} else {
							cds.IconView(c, "file", cds.IconSizeSM, pal.TextMuted)
						}
						ui.Text(c, banner).
							Font(cds.FontMono).
							FontSize(cds.TextCaption).
							FontWeight(600).
							TextColor(pal.TextPrimary).
							SingleLine().
							MinWidth(0)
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
								Padding(2, 7).
								Radius(cds.RadiusPill).
								Background(pal.Surface2).
								Border(1, pal.Border).
								Children(func() {
									if addCount > 0 {
										ui.Text(c, fmt.Sprintf("+%d", addCount)).
											Font(cds.FontMono).
											FontSize(11).
											FontWeight(600).
											TextColor(pal.Success).
											SingleLine()
									}
									if delCount > 0 {
										ui.Text(c, fmt.Sprintf("-%d", delCount)).
											Font(cds.FontMono).
											FontSize(11).
											FontWeight(600).
											TextColor(pal.Danger).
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
						if len(hunks) > 0 {
							ui.Row(c).
								Shrink(0).
								AlignItems(ui.Center).
								Gap(2).
								Padding(0, 4).
								Radius(cds.RadiusBtnSM).
								Background(pal.Surface0).
								Border(1, pal.Border).
								Children(func() {
									if cds.IconButtonSized(c, pal, "chevron-up", "上一处变更", 22, false).Clicked() {
										ds.diffHunkIdx = (ds.diffHunkIdx - 1 + len(hunks)) % len(hunks)
										ds.diffState.GoToHunk(ds.diffHunkIdx)
									}
									ui.Text(c, fmt.Sprintf("%d/%d", ds.diffHunkIdx+1, len(hunks))).
										Font(cds.FontMono).
										FontSize(cds.TextMicro).
										FontFeatures("tnum").
										TextColor(pal.TextMuted).
										Padding(0, 2).
										SingleLine().
										Shrink(0)
									if cds.IconButtonSized(c, pal, "chevron-down", "下一处变更", 22, false).Clicked() {
										ds.diffHunkIdx = (ds.diffHunkIdx + 1) % len(hunks)
										ds.diffState.GoToHunk(ds.diffHunkIdx)
									}
								})
							expandIcon, expandLabel := "unfold", "展开全部"
							if ds.diffExpandAll {
								expandIcon, expandLabel = "fold", "折叠上下文"
							}
							if cds.IconButtonSized(c, pal, expandIcon, expandLabel, 26, ds.diffExpandAll).Clicked() {
								ds.diffExpandAll = !ds.diffExpandAll
								if ds.diffExpandAll {
									ds.diffState.ExpandAll()
								} else {
									ds.diffState.CollapseAll()
								}
							}
						}
						if len(ds.diffEntries) > 1 {
							treeLabel := "折叠文件列表"
							if ds.fileTreeCollapsed {
								treeLabel = "展开文件列表"
							}
							if cds.IconButtonSized(c, pal, "sidebar", treeLabel, 26, !ds.fileTreeCollapsed).Clicked() {
								ds.fileTreeCollapsed = !ds.fileTreeCollapsed
							}
						}
						if cds.IconButtonSized(c, pal, layoutIcon, layoutLabel, 26, false).Clicked() {
							ds.diffLayoutManual = true
							if layout == editor.DiffUnified {
								ds.diffManualLayout = editor.DiffSplit
							} else {
								ds.diffManualLayout = editor.DiffUnified
							}
						}
						if cds.IconButtonSized(c, pal, "refresh", "刷新变更", 26, ds.diffLoading).Clicked() {
							ds.loadDiff(a, dir, stillActive)
						}
						if cds.IconButtonSized(c, pal, "close", "返回对话", 26, false).Clicked() {
							ds.showDiff = false
						}
					})
				})

			cds.Divider(c, pal)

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

			renderViewer := func(fillWidth bool) {
				viewerBg := pal.SheetBg
				col := ui.Column(c).Grow(1).MinWidth(0).MinHeight(0).Background(viewerBg)
				if fillWidth {
					col.FillWidth()
				} else {
					col.FillHeight()
				}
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
					ui.Column(c).Fill().Center().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
						ui.Text(c, "暂无差异").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
						if ds.diffRaw != "" {
							ui.Scroll(c).FillWidth().Grow(1).Padding(cds.Space2).Children(func() {
								ui.Text(c, ds.diffRaw).Font(cds.FontMono).FontSize(cds.TextCaption).TextColor(pal.TextSecondary)
							})
						}
					})
				})
			}

			if len(ds.diffEntries) <= 1 || ds.fileTreeCollapsed {
				renderViewer(true)
				return
			}

			ui.Row(c).FillWidth().Grow(1).MinHeight(0).MinWidth(0).Children(func() {
				entries := ds.diffEntries
				ds.diffFileList.Key = func(i int) any {
					if i >= 0 && i < len(entries) {
						return entries[i].Path
					}
					return i
				}
				ui.List(c, &ds.diffFileList, len(entries), func(i int) {
					entry := entries[i]
					active := entry.Path == ds.diffActivePath
					btn := ui.ButtonBase(c).
						FillWidth().
						Height(28).
						Padding(0, 8).
						Radius(5).
						Justify(ui.Start).
						AlignItems(ui.Center).
						Gap(cds.Space1).
						Label(entry.Path).
						Checked(active)
					cds.InteractiveCursor(btn)

					bg := ui.Transparent
					fg := pal.TextSecondary
					switch {
					case active:
						bg = pal.BrandSubtle
						fg = pal.TextPrimary
					case btn.Pressed():
						bg = pal.SurfacePressed
						fg = pal.TextPrimary
					case btn.Hovered():
						bg = pal.SurfaceHover
						fg = pal.TextPrimary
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
						if files != nil && dir != "" {
							m.Separator()
							if m.Item("打开文件预览").Chosen() {
								ds.showDiff = false
								files.openPreview(a, dir, relPath, stillActive)
							}
						}
					})
					btn.Children(func() {
						cds.FileTreeIcon(c, pal, filepath.Base(entry.Path), false, false, cds.IconSizeMD)
						ui.Text(c, entry.Path).
							Font(cds.FontMono).
							FontSize(cds.TextMicro).
							FontWeight(400).
							TextColor(fg).
							SingleLine().
							MinWidth(0).
							Grow(1)
						if st, ok := ds.diffFileStats[entry.Path]; ok && (st.Additions > 0 || st.Deletions > 0) {
							ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(3).Children(func() {
								if st.Additions > 0 {
									ui.Text(c, fmt.Sprintf("+%d", st.Additions)).
										Font(cds.FontMono).
										FontSize(11).
										TextColor(pal.Success).
										SingleLine()
								}
								if st.Deletions > 0 {
									ui.Text(c, fmt.Sprintf("-%d", st.Deletions)).
										Font(cds.FontMono).
										FontSize(11).
										TextColor(pal.Danger).
										SingleLine()
								}
							})
						}
						letter, letterColor, _ := diffStatusBadge(pal, entry.Status)
						ui.Text(c, letter).
							Width(12).
							Font(cds.FontMono).
							FontSize(11).
							FontWeight(700).
							TextColor(letterColor).
							SingleLine().
							Shrink(0)
					})
					if btn.Clicked() {
						if ds.enableCodeADE {
							ds.selectCodeDiffFile(a, dir, entry.Path, entry.Status, stillActive)
						} else {
							ds.loadFileDiffWithStatus(a, dir, entry.Path, entry.Status, stillActive)
						}
					}
				}).
					Width(228).
					FillHeight().
					Shrink(0).
					Padding(cds.Space1).
					Background(pal.Surface1).
					BorderWidth(0, 1, 0, 0).
					BorderColor(pal.Border)

				renderViewer(false)
			})
		})
}

func diffStatusBadge(pal cds.Palette, status string) (letter string, color ui.Color, label string) {
	switch {
	case strings.Contains(status, "U") || status == "AA" || status == "DD":
		return "U", pal.Danger, "合并冲突"
	case status == "??":
		return "?", pal.Success, "未跟踪"
	case strings.Contains(status, "A"):
		return "A", pal.Success, "新增文件"
	case strings.Contains(status, "D"):
		return "D", pal.Danger, "已删除"
	case strings.Contains(status, "R"):
		return "R", pal.Brand, "已重命名"
	case strings.Contains(status, "C"):
		return "C", pal.Brand, "已复制"
	default:
		return "M", pal.Warning, "已修改"
	}
}
