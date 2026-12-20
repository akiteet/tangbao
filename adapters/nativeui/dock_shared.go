package nativeui

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/events"
	"tangbao/internal/files"
)

const (
	dockDefaultMainSplitPct = float32(52)
	dockDefaultVertSplitPct = float32(50)
	dockMinMainWidthDIP     = float32(360)
	dockMinSideWidthDIP     = float32(260)
)

// workspaceFilesState holds shared file-tree and read-only preview state
// used by both Code and Bot workspace file dock cards.
type workspaceFilesState struct {
	treeSeq        uint64
	initDone       bool
	outline        ui.OutlineState[string]
	roots          []string
	children       map[string][]string
	nodes          map[string]files.FileNode
	childrenLoaded map[string]bool
	loadingDirs    map[string]bool
	projectDir     string
	treeLoading    bool
	treeErr        string
	selectedPath   string
	previewSeq     uint64
	previewText    string
	previewErr     string
	previewLoading bool
	previewEditor  editor.State
}

func (fs *workspaceFilesState) ensureInit() {
	if fs.initDone {
		return
	}
	fs.initDone = true
	fs.children = make(map[string][]string)
	fs.nodes = make(map[string]files.FileNode)
	fs.childrenLoaded = make(map[string]bool)
	fs.loadingDirs = make(map[string]bool)
}

func (fs *workspaceFilesState) loadTree(a *App, rootDir string, stillActive func(string) bool) {
	fs.ensureInit()
	if rootDir == "" {
		return
	}
	fs.treeSeq++
	seq := fs.treeSeq
	if fs.projectDir != rootDir {
		fs.roots = nil
		fs.nodes = make(map[string]files.FileNode)
		fs.outline = ui.OutlineState[string]{}
	}
	fs.projectDir = rootDir
	fs.treeErr = ""
	fs.closePreview()

	apply := func(root files.FileNode, err error) {
		fs.treeLoading = false
		if err != nil {
			fs.treeErr = err.Error()
			return
		}
		fs.roots = nil
		fs.children = make(map[string][]string)
		fs.nodes = make(map[string]files.FileNode)
		fs.childrenLoaded = make(map[string]bool)
		fs.loadingDirs = make(map[string]bool)

		fs.indexChildren("", root.Children, true)
		fs.roots = fs.children[""]
	}

	if a.win == nil {
		root, err := a.deps.Files.Tree(rootDir, 4)
		apply(root, err)
		return
	}
	fs.treeLoading = true
	fileSvc := a.deps.Files
	go func() {
		root, err := fileSvc.Tree(rootDir, 4)
		a.runOnUI(func() {
			if seq != fs.treeSeq || (stillActive != nil && !stillActive(rootDir)) {
				return
			}
			apply(root, err)
		})
	}()
}

func (fs *workspaceFilesState) indexChildren(parentRel string, children []files.FileNode, markLoaded bool) {
	fs.ensureInit()
	if len(children) == 0 {
		if markLoaded && parentRel != "" {
			fs.childrenLoaded[parentRel] = true
		}
		return
	}
	sorted := make([]files.FileNode, len(children))
	copy(sorted, children)
	sort.Slice(sorted, func(i, j int) bool {
		di := sorted[i].Type == "directory"
		dj := sorted[j].Type == "directory"
		if di != dj {
			return di
		}
		return strings.ToLower(sorted[i].Name) < strings.ToLower(sorted[j].Name)
	})

	paths := make([]string, 0, len(sorted))
	for _, ch := range sorted {
		rel := ch.Name
		if parentRel != "" {
			rel = filepath.Join(parentRel, ch.Name)
		}
		fs.nodes[rel] = ch
		paths = append(paths, rel)
		if ch.Type == "directory" && len(ch.Children) > 0 {
			fs.indexChildren(rel, ch.Children, true)
		}
	}
	fs.children[parentRel] = paths
	if markLoaded {
		fs.childrenLoaded[parentRel] = true
	}
}

func (fs *workspaceFilesState) loadDirChildren(a *App, rootDir, rel string, stillActive func(string) bool) {
	fs.ensureInit()
	if rootDir == "" || rel == "" || fs.loadingDirs[rel] {
		return
	}
	fullPath := filepath.Join(rootDir, rel)
	fs.loadingDirs[rel] = true
	seq := fs.treeSeq

	apply := func(nodes []files.FileNode, err error) {
		delete(fs.loadingDirs, rel)
		if err != nil {
			fs.childrenLoaded[rel] = true
			return
		}
		fs.indexChildren(rel, nodes, true)
	}

	if a.win == nil {
		nodes, err := a.deps.Files.ListDir(fullPath)
		apply(nodes, err)
		return
	}
	fileSvc := a.deps.Files
	go func() {
		nodes, err := fileSvc.ListDir(fullPath)
		a.runOnUI(func() {
			if seq != fs.treeSeq || (stillActive != nil && !stillActive(rootDir)) {
				return
			}
			apply(nodes, err)
		})
	}()
}

func (fs *workspaceFilesState) openPreview(a *App, rootDir, rel string, stillActive func(string) bool) {
	fs.previewSeq++
	seq := fs.previewSeq
	fs.ensureInit()
	if rootDir == "" || rel == "" {
		return
	}
	fs.selectedPath = rel
	fs.previewErr = ""
	fullPath := filepath.Join(rootDir, rel)

	apply := func(text string, err error) {
		fs.previewLoading = false
		if err != nil {
			fs.previewText = ""
			fs.previewErr = err.Error()
			return
		}
		fs.previewText = text
		buf := editor.NewBuffer(text)
		if lang := editor.LanguageFor(rel); lang != nil {
			buf.SetLanguage(lang)
		}
		fs.previewEditor = editor.State{
			Font:     ui.Font{Family: cds.FontMono, Size: cds.TextCode},
			Buffer:   buf,
			ReadOnly: true,
			Label:    rel,
		}
	}

	if a.win == nil {
		text, err := a.deps.Files.ReadFileText(fullPath)
		apply(text, err)
		return
	}
	fs.previewLoading = true
	fileSvc := a.deps.Files
	go func() {
		text, err := fileSvc.ReadFileText(fullPath)
		a.runOnUI(func() {
			if seq != fs.previewSeq || (stillActive != nil && !stillActive(rootDir)) {
				return
			}
			apply(text, err)
		})
	}()
}

func (fs *workspaceFilesState) closePreview() {
	fs.previewSeq++
	fs.selectedPath = ""
	fs.previewLoading = false
	fs.previewText = ""
	fs.previewErr = ""
	fs.previewEditor = editor.State{}
}

func (fs *workspaceFilesState) renderCard(
	a *App,
	c *ui.Context,
	pal cds.Palette,
	rootDir string,
	emptyDirMsg string,
	stillActive func(string) bool,
	onClose func(),
) {
	fs.ensureInit()
	title := "文件"
	if rootDir != "" {
		title = "文件 · " + a.projectDisplayName(rootDir)
	}

	renderDockCard(c, pal, "文件卡片", "folder", title, "关闭文件",
		func() {
			if rootDir != "" {
				if cds.IconButtonSized(c, pal, "refresh", "刷新文件树", cds.ButtonHeightXS, fs.treeLoading).Clicked() {
					fs.loadTree(a, rootDir, stillActive)
				}
			}
		},
		onClose,
		func() {
			if rootDir == "" {
				ui.Column(c).Fill().Center().Padding(cds.Space4).Children(func() {
					ui.Text(c, emptyDirMsg).FontSize(cds.TextCaption).TextColor(pal.TextMuted)
				})
				return
			}
			if fs.projectDir != rootDir && !fs.treeLoading {
				fs.loadTree(a, rootDir, stillActive)
			}

			if fs.treeLoading && len(fs.roots) == 0 {
				ui.Column(c).Fill().Center().Padding(cds.Space4).Children(func() {
					ui.Text(c, "正在加载文件树…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
				})
				return
			}
			if fs.treeErr != "" {
				ui.Column(c).Fill().Center().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
					cds.BoundedStatusBanner(c, pal, "读取文件树失败："+fs.treeErr, cds.ToneDanger, 160)
					if cds.IconButtonSized(c, pal, "refresh", "重试", cds.ButtonHeightSM, false).Shrink(0).Clicked() {
						fs.loadTree(a, rootDir, stillActive)
					}
				})
				return
			}
			if len(fs.roots) == 0 {
				ui.Column(c).Fill().Center().Padding(cds.Space4).Children(func() {
					ui.Text(c, "目录为空").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
				})
				return
			}

			ui.Column(c).FillWidth().Grow(1).MinHeight(0).Padding(cds.Space1).Children(func() {
				ui.Outline(c, &fs.outline, fs.roots,
					func(path string) []string {
						node, ok := fs.nodes[path]
						if !ok || node.Type != "directory" {
							return nil
						}
						if fs.outline.Open.Has(path) && !fs.childrenLoaded[path] {
							fs.loadDirChildren(a, rootDir, path, stillActive)
						}
						if children := fs.children[path]; children != nil {
							return children
						}
						// A non-nil slice keeps the disclosure arrow on unloaded folders.
						return []string{}
					},
					func(path string) {
						node := fs.nodes[path]
						isDir := node.Type == "directory"
						expanded := isDir && fs.outline.Open.Has(path)
						row := ui.ButtonBase(c).
							FillWidth().
							Height(26).
							MinWidth(0).
							Shrink(1).
							Padding(0, 6).
							Radius(6).
							Justify(ui.Start).
							AlignItems(ui.Center).
							Gap(6).
							Clip().
							Label(filepath.Base(path))
						togglePreview := func() {
							if fs.selectedPath == path {
								fs.closePreview()
							} else {
								fs.openPreview(a, rootDir, path, stillActive)
							}
						}
						row.ContextMenu(func(m *ui.Menu) {
							full := filepath.Join(rootDir, path)
							if !isDir {
								action := "打开预览"
								if fs.selectedPath == path {
									action = "关闭预览"
								}
								if m.Item(action).Chosen() {
									togglePreview()
								}
							}
							if m.Item("在资源管理器中显示").Disabled(a.deps.ShowInFolder == nil).Chosen() {
								if err := a.deps.ShowInFolder(full); err != nil {
									a.Notify("无法定位文件：" + err.Error())
								}
							}
							m.Separator()
							if m.Item("复制").Chosen() {
								data, err := transfer.FileData(full)
								if err != nil {
									a.Notify("无法复制：" + err.Error())
								} else {
									c.Services().WriteClipboardData(data)
								}
							}
							if m.Item("复制路径").Chosen() {
								c.WriteClipboard(full)
							}
							if m.Item("复制相对路径").Chosen() {
								c.WriteClipboard(path)
							}
							if m.Item("复制名称").Chosen() {
								c.WriteClipboard(filepath.Base(path))
							}
						})
						if row.Clicked() {
							if !isDir {
								togglePreview()
							} else if fs.outline.Open.Has(path) {
								fs.outline.Open.Remove(path)
							} else {
								fs.outline.Open.Add(path)
								if !fs.childrenLoaded[path] {
									fs.loadDirChildren(a, rootDir, path, stillActive)
								}
							}
						}

						selected := path == fs.selectedPath
						bg := ui.Transparent
						fg := pal.TextSecondary
						switch {
						case selected:
							bg = pal.Brand.Alpha(0.10)
							fg = pal.TextPrimary
						case row.Hovered():
							bg = pal.SurfaceHover
						}
						row.Background(bg).Children(func() {
							cds.FileTreeIcon(c, pal, filepath.Base(path), isDir, expanded, cds.IconSizeMD)
							ui.Text(c, filepath.Base(path)).
								FontSize(cds.TextCaption).
								FontWeight(boolWeight(selected)).
								TextColor(fg).
								SingleLine().
								MinWidth(0).
								Grow(1)
						})
					},
				).Grow(1).FillWidth().MinHeight(0)
			})
		},
	)
}

func (fs *workspaceFilesState) renderPreviewBody(c *ui.Context, pal cds.Palette) {
	switch {
	case fs.selectedPath == "":
		return
	case fs.previewLoading:
		ui.Box(c).FillWidth().Grow(1).MinHeight(0).Center().Children(func() {
			ui.Text(c, "正在读取文件…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
		})
	case fs.previewErr != "":
		ui.Box(c).FillWidth().Grow(1).MinHeight(0).Padding(cds.Space3).Children(func() {
			cds.BoundedStatusBanner(c, pal, "无法预览文件："+fs.previewErr, cds.ToneDanger, 160)
		})
	default:
		editor.View(c, &fs.previewEditor).Grow(1).FillWidth().MinHeight(0)
	}
}

func renderDockCard(c *ui.Context, pal cds.Palette, cardLabel, icon, title, closeLabel string, headerActions func(), onClose func(), body func()) {
	cds.FloatingSheet(c, pal).
		Label(cardLabel).
		Children(func() {
			ui.Row(c).
				FillWidth().
				Height(cds.WorkspaceTabHeight).
				Shrink(0).
				Padding(0, cds.Space2, 0, cds.Space3).
				Gap(cds.Space2).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Background(pal.Surface1).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).MinWidth(0).Clip().Children(func() {
						cds.IconView(c, icon, cds.IconSizeSM, pal.TextMuted)
						ui.Text(c, title).
							FontSize(cds.TextCaption).
							FontWeight(cds.WeightSemibold).
							TextColor(pal.TextPrimary).
							SingleLine().
							MinWidth(0).
							Grow(1)
					})
					ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Shrink(0).Children(func() {
						if headerActions != nil {
							headerActions()
						}
						if cds.IconButtonSized(c, pal, "close", closeLabel, cds.ButtonHeightXS, false).Clicked() && onClose != nil {
							onClose()
						}
					})
				})
			cds.Divider(c, pal)
			ui.Column(c).
				FillWidth().
				Grow(1).
				MinHeight(0).
				MinWidth(0).
				Children(body)
		})
}

func renderWorkspaceDockPane(c *ui.Context, pal cds.Palette, showTerm, showFiles bool, vertPct *float32, termCard, filesCard func()) {
	pane := ui.Column(c).
		Fill().
		MinWidth(0).
		MinHeight(0).
		Background(pal.CanvasBg).
		Children(func() {
			switch {
			case showTerm && showFiles:
				if *vertPct <= 0 || *vertPct >= 100 {
					*vertPct = dockDefaultVertSplitPct
				}
				cds.FloatingSplit(c, pal, vertPct, true, termCard, filesCard)
			case showTerm:
				termCard()
			case showFiles:
				filesCard()
			}
		})
	cds.ApplyEnter(c, pane, cds.MotionDrawer)
}

func (a *App) effectiveDark() bool {
	switch cds.ThemeMode(a.themeMode) {
	case cds.ThemeDark:
		return true
	case cds.ThemeLight:
		return false
	default:
		return a.lastDark
	}
}

type terminalThemeStamp struct {
	synced bool
	dark   bool
	bg     ui.Color
	brand  ui.Color
}

func newTerminalThemeStamp(pal cds.Palette) terminalThemeStamp {
	return terminalThemeStamp{
		synced: true,
		dark:   pal.Dark,
		bg:     pal.SheetBg,
		brand:  pal.Brand,
	}
}

func terminalThemePair(accent ui.Color) (light, dark *myterminal.Theme) {
	lPal := cds.LightPaletteWithAccent(accent)
	dPal := cds.DarkPaletteWithAccent(accent)
	return cdsTerminalTheme(lPal), cdsTerminalTheme(dPal)
}

func cdsTerminalTheme(pal cds.Palette) *myterminal.Theme {
	var palette [16]ui.Color
	if pal.Dark {
		palette = [16]ui.Color{
			ui.Hex("#2c2c2a"), ui.Hex("#e06c65"), ui.Hex("#4cc38a"), ui.Hex("#e5b54b"),
			ui.Hex("#6da7ec"), ui.Hex("#c688e8"), ui.Hex("#4fc1cf"), ui.Hex("#d4d3cc"),
			ui.Hex("#787670"), ui.Hex("#f87171"), ui.Hex("#6ee7b7"), ui.Hex("#fbbf24"),
			ui.Hex("#93c5fd"), ui.Hex("#ddb4f6"), ui.Hex("#67e8f9"), ui.Hex("#f5f4f0"),
		}
	} else {
		palette = [16]ui.Color{
			ui.Hex("#1f1f1d"), ui.Hex("#c4342d"), ui.Hex("#157f4b"), ui.Hex("#9a6700"),
			ui.Hex("#1d5bbf"), ui.Hex("#8e3ea8"), ui.Hex("#0e7a8a"), ui.Hex("#52514e"),
			ui.Hex("#6e6c67"), ui.Hex("#dc2626"), ui.Hex("#16a34a"), ui.Hex("#b45309"),
			ui.Hex("#2563eb"), ui.Hex("#a855f7"), ui.Hex("#0891b2"), ui.Hex("#1c1c1a"),
		}
	}
	return &myterminal.Theme{
		Foreground:         pal.TextPrimary,
		Background:         pal.SheetBg,
		Cursor:             pal.Brand,
		CursorText:         pal.BrandText,
		Selection:          pal.Brand.Alpha(0.24),
		Search:             pal.WarningSubtle,
		SearchText:         pal.TextPrimary,
		SearchSelected:     pal.Warning,
		SearchSelectedText: cds.Gray900,
		Palette:            palette,
	}
}

func terminalThemeEnv(dark bool) []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(strings.ToUpper(kv), "COLORFGBG=") {
			continue
		}
		out = append(out, kv)
	}
	if dark {
		out = append(out, "COLORFGBG=15;0")
	} else {
		out = append(out, "COLORFGBG=0;15")
	}
	return out
}

func colorSchemeReportSequence(dark bool) []byte {
	if dark {
		return []byte("\x1b[?997;1n")
	}
	return []byte("\x1b[?997;2n")
}

type terminalSnapshotModes struct {
	colorScheme    bool // DEC private mode 2031
	interactiveTUI bool // Active TUI-only modes (never set by idle cmd/powershell/pwsh/bash)
}

// inspectTerminalSnapshotModes scans a Ghostty VT snapshot for active DEC
// private modes and Kitty keyboard flags.
func inspectTerminalSnapshotModes(snap []byte) terminalSnapshotModes {
	var decModes [6]bool // 0:2031, 1:5522, 2:2048, 3:1049/1047/47, 4:mouse(1000/1002/1003/1006), 5:kittyKbd
	kittyStack := 0
	for i := 0; i+2 < len(snap); i++ {
		if snap[i] != 0x1b || snap[i+1] != '[' {
			continue
		}
		j := i + 2
		switch snap[j] {
		case '?':
			j++
			start := j
			for j < len(snap) && ((snap[j] >= '0' && snap[j] <= '9') || snap[j] == ';') {
				j++
			}
			if j >= len(snap) || (snap[j] != 'h' && snap[j] != 'l') || j == start {
				continue
			}
			on := snap[j] == 'h'
			val := 0
			hasDigits := false
			apply := func(mode int) {
				switch mode {
				case 2031:
					decModes[0] = on
				case 5522:
					decModes[1] = on
				case 2048:
					decModes[2] = on
				case 1049, 1047, 47:
					decModes[3] = on
				case 1000, 1002, 1003, 1006:
					decModes[4] = on
				}
			}
			for k := start; k < j; k++ {
				if snap[k] == ';' {
					if hasDigits {
						apply(val)
						val = 0
						hasDigits = false
					}
					continue
				}
				val = val*10 + int(snap[k]-'0')
				hasDigits = true
			}
			if hasDigits {
				apply(val)
			}
			i = j
		case '>':
			j++
			start := j
			val := 0
			for j < len(snap) && snap[j] >= '0' && snap[j] <= '9' {
				val = val*10 + int(snap[j]-'0')
				j++
			}
			if j < len(snap) && snap[j] == 'u' {
				if j > start && val > 0 {
					kittyStack++
					decModes[5] = true
				}
				i = j
			}
		case '<':
			j++
			for j < len(snap) && snap[j] >= '0' && snap[j] <= '9' {
				j++
			}
			if j < len(snap) && snap[j] == 'u' {
				if kittyStack > 0 {
					kittyStack--
				}
				decModes[5] = kittyStack > 0
				i = j
			}
		}
	}
	return terminalSnapshotModes{
		colorScheme:    decModes[0],
		interactiveTUI: decModes[1] || decModes[2] || decModes[3] || decModes[4] || decModes[5],
	}
}

func applyInitialTerminalTheme(term *myterminal.Terminal, dark bool, accent ui.Color, stamp *terminalThemeStamp) {
	if term == nil {
		return
	}
	pal := cds.LightPaletteWithAccent(accent)
	if dark {
		pal = cds.DarkPaletteWithAccent(accent)
	}
	lightTheme, darkTheme := terminalThemePair(pal.Brand)
	activeTheme := lightTheme
	if pal.Dark {
		activeTheme = darkTheme
	}
	term.SetTheme(lightTheme, darkTheme)
	term.UseTheme(activeTheme)
	if stamp != nil {
		*stamp = newTerminalThemeStamp(pal)
	}
}

func syncTerminalTheme(term *myterminal.Terminal, pal cds.Palette, stamp *terminalThemeStamp) {
	syncTerminalThemeForOS(term, pal, stamp, runtime.GOOS)
}

func syncTerminalThemeForOS(term *myterminal.Terminal, pal cds.Palette, stamp *terminalThemeStamp, goos string) {
	if term == nil || stamp == nil {
		return
	}
	if stamp.synced && stamp.dark == pal.Dark && stamp.bg == pal.SheetBg && stamp.brand == pal.Brand {
		return
	}
	wasSynced := stamp.synced
	darkChanged := wasSynced && stamp.dark != pal.Dark

	lightTheme, darkTheme := terminalThemePair(pal.Brand)
	activeTheme := lightTheme
	if pal.Dark {
		activeTheme = darkTheme
	}
	// Update both Options.Theme/DarkTheme (used by terminal.View on every frame)
	// and the active VT theme (applied immediately even for hidden/inactive tabs
	// and emitting Mode 2031 CSI ? 997 reports when subscribed).
	term.SetTheme(lightTheme, darkTheme)
	term.UseTheme(activeTheme)

	// On Windows, legacy ConPTY intercepts DECRQM (?2031$p) with "unrecognized"
	// (?2031;0$y) and swallows OSC 11 queries, so modern TUIs (e.g. omp/pi-tui)
	// never send ?2031h even though they actively parse CSI ? 997 ; 1/2 n reports
	// over ConPTY. Push the report only when an interactive TUI mode is active
	// (never to idle cmd/powershell/pwsh/bash prompts) and Mode 2031 wasn't
	// already enabled (avoiding duplicate reports).
	if darkChanged && goos == "windows" {
		modes := inspectTerminalSnapshotModes(term.Snapshot())
		if !modes.colorScheme && modes.interactiveTUI {
			term.Send(colorSchemeReportSequence(pal.Dark))
		}
	}
	*stamp = newTerminalThemeStamp(pal)
}

func (a *App) renderTerminalDockCardBody(
	c *ui.Context,
	pal cds.Palette,
	title string,
	loading bool,
	ready bool,
	term *myterminal.Terminal,
	handle *ui.Handle,
	errMsg string,
	headless bool,
	headlessMsg string,
	onRestart func(),
	onClose func(),
) {
	renderDockCard(c, pal, "终端卡片", "terminal", title, "关闭终端",
		func() {
			if cds.IconButtonSized(c, pal, "refresh", "重启终端", cds.ButtonHeightXS, loading).Disabled(loading).Clicked() && onRestart != nil {
				onRestart()
			}
		},
		onClose,
		func() {
			if ready && term != nil {
				myterminal.View(c, term).Bind(handle).Grow(1).FillWidth().MinHeight(0)
				return
			}
			if loading {
				ui.Column(c).Fill().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
					cds.SurfaceCard(c, pal, cds.RadiusCard).FillWidth().Padding(cds.Space4).Gap(cds.Space1).Children(func() {
						ui.Text(c, "正在初始化终端…").FontSize(cds.TextFootnote).FontWeight(cds.WeightSemibold).TextColor(pal.TextPrimary)
					})
				})
				return
			}
			msg := errMsg
			if msg == "" && headless && headlessMsg != "" {
				msg = headlessMsg
			}
			if msg == "" {
				msg = "当前环境未加载嵌入式终端组件。"
			}
			ui.Column(c).Fill().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
				cds.SurfaceCard(c, pal, cds.RadiusCard).FillWidth().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
					ui.Text(c, "终端暂不可用").FontSize(cds.TextFootnote).FontWeight(cds.WeightSemibold).TextColor(pal.TextPrimary)
					ui.Scroll(c).FillWidth().MaxHeight(160).MinWidth(0).Children(func() {
						ui.Text(c, msg).FontSize(cds.TextCaption).TextColor(pal.TextMuted).FillWidth().MinWidth(0).Selectable()
					})
					if !headless && onRestart != nil && cds.IconButtonSized(c, pal, "refresh", "重试初始化", cds.ButtonHeightSM, false).Shrink(0).Clicked() {
						onRestart()
					}
				})
			})
		},
	)
}

const continueTruncatedPrompt = "请从刚才被截断的位置无缝继续完成剩余内容，不要重复前文。"

// normalizeStopKind maps Bot and Code stop/status strings to "aborted", "length", "error", or "".
func normalizeStopKind(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case string(events.StopReasonAborted), string(events.RunStatusCancelled):
		return "aborted"
	case string(events.StopReasonLength):
		return "length"
	case string(events.StopReasonError), string(events.RunStatusFailed):
		return "error"
	default:
		return ""
	}
}

// renderTurnFooter renders the unified stop-reason badge, truncation/error recovery
// actions, and copy/branch micro-actions below an assistant turn in Bot and Code.
func (a *App) renderTurnFooter(
	c *ui.Context,
	pal cds.Palette,
	stopReason string,
	canRecover bool,
	copyText string,
	canBranch bool,
	onContinue func(),
	onRetry func(),
	onBranch func(),
) {
	kind := normalizeStopKind(stopReason)
	hasBadge := kind != ""
	hasCopy := copyText != ""
	showBranch := canBranch && onBranch != nil
	if !hasBadge && !hasCopy && !showBranch {
		return
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space1).Wrap().Children(func() {
		switch kind {
		case "aborted":
			cds.Badge(c, pal, "已停止", cds.ToneWarning)
		case "length":
			cds.Badge(c, pal, "达到长度上限", cds.ToneWarning)
			if canRecover && onContinue != nil {
				if a.miniIconAction(c, pal, "chevron-right", "继续", false).Clicked() {
					onContinue()
				}
			}
		case "error":
			cds.Badge(c, pal, "执行异常", cds.ToneDanger)
			if canRecover && onRetry != nil {
				if a.miniIconAction(c, pal, "refresh", "重试本轮", false).Clicked() {
					onRetry()
				}
			}
		}
		if hasCopy {
			if a.miniIconAction(c, pal, "copy", "复制回复", false).Clicked() {
				c.WriteClipboard(copyText)
				a.Notify("已复制到剪贴板")
			}
		}
		if showBranch {
			if a.miniIconAction(c, pal, "branch", "从此分支", false).Clicked() {
				onBranch()
			}
		}
	})
}
