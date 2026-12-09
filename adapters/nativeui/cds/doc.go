// Package cds implements Tangbao's native Claude Design System (CDS) tokens,
// inline SVG icons, layout shells, overlays, conversation widgets, and settings
// primitives on top of github.com/egoist/mygo/ui.
//
// This package is pure UI and must not import tangbao/internal/**.
//
// # API 清单（供下游 Shell / Chat / Code / Settings 消费）
//
// ## 1. 令牌与主题 (tokens.go)
//   - ThemeMode: ThemeAuto, ThemeLight, ThemeDark
//   - 颜色常量: Clay, ClayEmphasized (#c6613f), ClayHoverLight, ClayHoverDark, ClayLightBg, Gray0..Gray900
//   - 布局常量: HeaderHeight (45), SidebarWidth (288), SidebarRailWidth (56),
//     ContentMaxWidth (768), PagePadding (32), DrawerWidth (360),
//     ModalMaxWidth (560), SettingsModalMaxWidth (1152), SettingsModalMaxHeight (720)
//   - 按钮阶梯常量: ButtonHeightXS (24), ButtonHeightSM (28), ButtonHeightMD (32), ButtonHeightLG (40),
//     RadiusBtnXS (6), RadiusBtnSM (8), RadiusBtnMD (8), RadiusBtnLG (12)
//   - 图标尺寸常量: IconSizeXS (12), IconSizeSM (14), IconSizeMD (16), IconSizeLG (20), IconSizeXL (24)
//   - 圆角常量: RadiusPill (999), RadiusBubble (20), RadiusModal (18), RadiusCard (16),
//     RadiusComposer (20), RadiusUserBubble (11.29), RadiusPanel (10), RadiusBtn (8), RadiusBtnXS (6)
//   - 排版常量: TextMicro (12), TextCaption (13), TextCode (14), TextFootnote (14),
//     TextUserBubble (14), TextBody (15), TextHeading (16), TextTitle (20), TextDisplay (38),
//     LineHeightBody (1.625), LineHeightTight (1.35), LineHeightCode (1.5),
//     FontSans, FontSerif, FontMono
//   - 间距常量: Space1 (4), Space2 (8), Space3 (12), Space4 (16), Space5 (20), Space6 (24), Space8 (32)
//   - Palette / LightPalette() / DarkPalette() / Theme(dark bool) *ui.Theme
//   - Motion (Snap, Base, Sheet, Follow, FollowEnabled, ReduceMotion)
//     - EffectiveMotion(c *ui.Context) Motion
//     - ApplyMotion(c *ui.Context, m Motion)
//     - (Motion).FollowAllowed() bool
//     - (Motion).FollowTransition(match any) ui.ElementTransition
//   - Resolve(c *ui.Context, mode ThemeMode) (Palette, Motion, bool)
//   - StatusKind: StatusActive, StatusReady, StatusPending, StatusRunning, StatusSuccess, StatusError
//   - StatusColor(pal Palette, status StatusKind) ui.Color
//   - ParseStatus(s string) StatusKind
//
// ## 2. 图标 (icons.go)
//   - Icon(name string) *ui.SVG
//   - IconNames() []string
//   - IconView(c *ui.Context, name string, size float32, color ui.Color) ui.Element
//   - IconButton(c *ui.Context, pal Palette, name, tooltip string, active bool) ui.Element
//   - IconButtonSized(c *ui.Context, pal Palette, name, tooltip string, size float32, active bool) ui.Element
//
// ## 3. 基础原语 (primitives.go)
//   - Tone: ToneNeutral, ToneBrand, ToneSuccess, ToneWarning, ToneDanger
//   - ButtonVariant: ButtonPrimary, ButtonSecondary, ButtonGhost, ButtonDanger, ButtonGhostDanger
//   - ButtonSize: ButtonXS, ButtonSM, ButtonMD, ButtonLG
//   - ButtonMetrics(size ButtonSize) (height, radius, padX, fontSize float32)
//   - SurfaceCard(c *ui.Context, pal Palette, radius float32) ui.Element
//   - Panel(c *ui.Context, pal Palette, radius float32) ui.Element
//   - Divider(c *ui.Context, pal Palette) ui.Element
//   - VerticalDivider(c *ui.Context, pal Palette) ui.Element
//   - Badge(c *ui.Context, pal Palette, label string, tone Tone) ui.Element
//   - Button(c *ui.Context, pal Palette, label string, variant ButtonVariant) ui.Element
//   - ButtonSized(c *ui.Context, pal Palette, label string, variant ButtonVariant, size ButtonSize) ui.Element
//   - StatusDot(c *ui.Context, pal Palette, status StatusKind) ui.Element
//   - HelpTipButton(c *ui.Context, pal Palette, text string) ui.Element
//   - HelpTipButtonWithTitle(c *ui.Context, pal Palette, title, text string) ui.Element
//
// ## 4. 侧栏 (sidebar.go)
//   - Workspace: WorkspaceChat, WorkspaceCode
//   - WorkspaceSwitcher(c *ui.Context, pal Palette, active *Workspace, labels []string) ui.Element
//   - SidebarShell(c *ui.Context, pal Palette, collapsed bool, header, body, footer func()) ui.Element
//   - NavSectionHeader(c *ui.Context, pal Palette, title string) ui.Element
//   - NavRow(c *ui.Context, pal Palette, title, meta string, active bool, icon string) ui.Element
//   - RailButton(c *ui.Context, pal Palette, icon, tooltip string, active bool) ui.Element
//   - BrandFooter(c *ui.Context, pal Palette, collapsed bool, onSettings func()) ui.Element
//
// ## 5. 顶栏 (topbar.go)
//   - TopBar(c *ui.Context, pal Palette, left, right func()) ui.Element
//   - Chip(c *ui.Context, pal Palette, text string, tone Tone) ui.Element
//   - ChipWithIcon(c *ui.Context, pal Palette, icon, text string, tone Tone) ui.Element
//   - ContextMeter(c *ui.Context, pal Palette, used, total int) ui.Element
//   - RunPhase / RunPhaseLabel(phase RunPhase) string
//   - RunStatusCapsule(c *ui.Context, pal Palette, phase RunPhase, detail string) ui.Element
//
// ## 6. 输入栏 Composer (composer.go)
//   - ComposerCard(c *ui.Context, pal Palette, radius float32, body func() ui.Element) ui.Element
//   - ComposerInput(c *ui.Context, pal Palette, value *string, placeholder string) ui.Element
//   - ComposerFooter(c *ui.Context, pal Palette, left, right func()) ui.Element
//   - ComposerActions(c *ui.Context, pal Palette, streaming, canSend bool, onSend, onStop func()) ui.Element
//
// ## 7. 面板与浮层 (overlays.go)
//   - Drawer(c *ui.Context, pal Palette, open *bool, title string, body func()) ui.Element
//   - ModalShell(c *ui.Context, pal Palette, open *bool, title string, body func()) ui.Element
//   - ModalShellSized(c *ui.Context, pal Palette, open *bool, title string, width, maxHeight float32, body func()) ui.Element
//   - CommandItem
//   - CommandPalette(c *ui.Context, pal Palette, open *bool, query *string, items []CommandItem, onRun func(id string)) ui.Element
//   - ConfirmDialog(c *ui.Context, pal Palette, open *bool, title, message, confirmLabel, cancelLabel string, danger bool, onConfirm func()) ui.Element
//
// ## 8. 对话件 (chat.go)
//   - ApprovalState: ApprovalPending, ApprovalApproved, ApprovalAlways, ApprovalDenied
//   - 审批决策常量: DecisionAllowOnce, DecisionAllowAlways, DecisionDeny
//   - ThinkingAccordion(c *ui.Context, pal Palette, open *bool, streaming bool, text string) ui.Element
//   - ToolRow(c *ui.Context, pal Palette, name, status, summary string) ui.Element
//   - ApprovalCard(c *ui.Context, pal Palette, title, toolName, argsJSON string, state ApprovalState, onDecision func(string)) ui.Element
//   - EmptyState(c *ui.Context, pal Palette, title, hint string) ui.Element
//   - MarkdownColumn(c *ui.Context, body func()) ui.Element
//   - UserBubble(c *ui.Context, pal Palette, text string) ui.Element
//   - AssistantBubble(c *ui.Context, pal Palette, body func()) ui.Element
//
// ## 9. 设置页原语 (settings.go)
//   - SettingsNavItem
//   - SettingsNav(c *ui.Context, pal Palette, items []SettingsNavItem, selected *int) ui.Element
//   - SettingRow(c *ui.Context, pal Palette, label, hint string, control func()) ui.Element
//   - SettingsSection(c *ui.Context, pal Palette, title, description string, body func()) ui.Element
//   - DangerButton(c *ui.Context, pal Palette, label string) ui.Element
package cds
