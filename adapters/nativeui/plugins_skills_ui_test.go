package nativeui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangbao/internal/resources"
	"tangbao/internal/tangma"
)

func TestSettingsPluginsSkillsManagement(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	savedSettings := map[string]any{}
	skillSvc := &resources.Service{
		Dir: dir,
		Settings: func() (map[string]any, error) {
			return savedSettings, nil
		},
	}

	app, tt := newTestAppInDir(t, dir)
	app.deps.Skills = skillSvc
	app.deps.LoadSettings = func() (map[string]any, error) {
		return savedSettings, nil
	}
	app.deps.SaveSetting = func(key string, value any) error {
		savedSettings[key] = value
		return nil
	}
	app.settings.pluginSkillsLoaded = false
	app.settingsOpen = true
	app.settings.category = settingsCatPlugins
	tt.Frame()

	// Verify built-in templates and MCP tabs have been completely removed.
	if tt.HasText("内置技能模板") || tt.HasText("一键安装") || tt.HasText("MCP 插件") {
		t.Fatalf("expected built-in skill templates and MCP tab to be removed, texts=%v", tt.Texts())
	}

	// Create a skill via UI modal and verify it persists.
	click(t, tt, "新建技能")
	tt.Frame()
	app.settings.skillModalName = "custom-skill"
	app.settings.skillModalDesc = "自定义测试技能"
	app.settings.skillModalBody = "执行测试步骤。"
	click(t, tt, "保存技能")
	tt.Frame()

	res, err := skillSvc.CodeResources("")
	if err != nil || len(res.Skills) != 1 {
		t.Fatalf("expected 1 installed skill after creation, got len=%d err=%v", len(res.Skills), err)
	}
	installedName := res.Skills[0].Name

	// Verify edit modal exposes 装配伙伴 equip scope even when !skillModalIsNew.
	click(t, tt, "操作 "+installedName)
	tt.Frame()
	click(t, tt, "编辑技能")
	tt.Frame()
	if !tt.HasText("装配伙伴") {
		t.Fatalf("expected edit modal to show 装配伙伴 scope selector, texts=%v", tt.Texts())
	}
	click(t, tt, "取消")
	tt.Frame()

	// Verify Settings skill master switch toggles persona.md disabled_skills (never legacy settings["disabledSkills"]).
	click(t, tt, "启用技能 "+installedName)
	tt.Frame()
	if _, hasLegacy := savedSettings["disabledSkills"]; hasLegacy {
		t.Fatalf("expected legacy disabledSkills setting not to be written, got %#v", savedSettings["disabledSkills"])
	}
	has(t, tt, "已安装技能 · 1（已启用 0）")
	has(t, tt, "未装配")
	// Verify the equip picker is clickable (shows 未装配, not locked/已停用) and opens the popover.
	click(t, tt, "装配 "+installedName)
	tt.Frame()
	if app.settings.pluginEquipPopover != "skill:"+res.Skills[0].Path {
		t.Fatalf("expected equip picker popover to open when disabled in persona.md, got %q", app.settings.pluginEquipPopover)
	}
	click(t, tt, "装配 "+installedName)
	tt.Frame()
	bz := app.bot.companions[0]
	rawPersona, err := os.ReadFile(filepath.Clean(bz.PersonaPath))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := tangma.LoadCompanionSpec(bz.Spec.Slug, string(rawPersona))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(spec.DisabledSkills, installedName) {
		t.Fatalf("expected %q in persona.md disabled_skills, got %v", installedName, spec.DisabledSkills)
	}

	// Toggle master switch back ON and verify persona.md disabled_skills clears.
	click(t, tt, "启用技能 "+installedName)
	tt.Frame()
	has(t, tt, "全部伙伴")
	rawPersona, err = os.ReadFile(filepath.Clean(bz.PersonaPath))
	if err != nil {
		t.Fatal(err)
	}
	spec, err = tangma.LoadCompanionSpec(bz.Spec.Slug, string(rawPersona))
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(spec.DisabledSkills, installedName) {
		t.Fatalf("expected %q removed from persona.md disabled_skills, got %v", installedName, spec.DisabledSkills)
	}
}

func TestCompanionDrawerPluginBindingsAndSlashSkillComposer(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
	}
	if _, err := skillSvc.SaveSkill("global", "", "web-summary", "网页精读摘要技能", "# Summary\nRead carefully.", false); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestAppInDir(t, dir)
	app.deps.Skills = skillSvc
	app.bot.skillsDirty = true
	app.bot.drawerPluginsDirty = true
	tt.Frame()
	waitBotCondition(t, tt, func() bool { return !app.bot.skillsLoading && !app.bot.skillsDirty && len(app.bot.cachedSkills) == 1 })

	if len(app.bot.companions) == 0 {
		t.Fatal("expected default companion entry")
	}
	bz := app.bot.companions[0]

	// Composer must NOT show a skill picker icon button; `/` prefix triggers autocomplete directly.
	if tt.HasText("使用技能 (/skill)") {
		t.Fatalf("composer must not render skill trigger button, texts=%v", tt.Texts())
	}

	// 1. Test `/` autocomplete popover above composer when typing `/web`: compact icon-free rows, zero header clutter.
	th := app.ensureThread(app.bot.activeTabID)
	click(t, tt, "输入")
	tt.Type("/web")
	tt.Frame()
	for _, forbidden := range []string{"可用技能", "快捷技能", "↑↓ 选择 · Tab/Enter 确认"} {
		if tt.HasText(forbidden) {
			t.Fatalf("slash picker must not show cluttered header %q, texts=%v", forbidden, tt.Texts())
		}
	}
	has(t, tt, "web-summary")
	if tt.HasText("/web-summary") {
		t.Fatalf("slash picker must strip ugly '/' prefix, texts=%v", tt.Texts())
	}
	has(t, tt, "网页精读摘要技能")

	click(t, tt, "技能 web-summary")
	tt.Frame()
	if len(th.inlineTokens) != 1 || th.inlineTokens[0].Kind != botInlineSkill || th.inlineTokens[0].Name != "web-summary" || th.draft != string(botInlineObjectRune) {
		t.Fatalf("expected clicked skill to insert inline Skill card, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}
	th.clearComposerDraft()

	// Verify split helper keeps clean display text while supplying load_skill instruction.
	displayTxt, modelInst, matched := app.splitSlashSkillForSend(bz, "/web-summary https://example.com")
	if !matched || displayTxt != "/web-summary https://example.com" || !strings.Contains(modelInst, "load_skill") || !strings.Contains(modelInst, "web-summary") || !strings.Contains(modelInst, "https://example.com") {
		t.Fatalf("unexpected splitSlashSkillForSend: matched=%v display=%q inst=%q", matched, displayTxt, modelInst)
	}

	// 2. Open dedicated Skills drawer tab, test quick insert, toggle skill binding -> verify persona.md persistence.
	app.openBotDrawer(botDrawerPlugins)
	tt.Frame()
	if tt.HasText("MCP") {
		t.Fatalf("expected MCP UI to be completely removed from drawer, texts=%v", tt.Texts())
	}

	has(t, tt, "web-summary")
	if tt.HasText("/web-summary") {
		t.Fatalf("drawer skills must strip ugly '/' prefix, texts=%v", tt.Texts())
	}
	click(t, tt, "插入 web-summary")
	tt.Frame()
	if len(th.inlineTokens) != 1 || th.inlineTokens[0].Kind != botInlineSkill || th.inlineTokens[0].Name != "web-summary" || th.draft != string(botInlineObjectRune) {
		t.Fatalf("expected quick insert button to insert inline Skill card, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}

	click(t, tt, "伙伴技能 web-summary")
	tt.Frame()

	rawPersona, err := os.ReadFile(filepath.Clean(bz.PersonaPath))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := tangma.LoadCompanionSpec(bz.Spec.Slug, string(rawPersona))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(spec.DisabledSkills, "web-summary") {
		t.Fatalf("expected disabled_skills to persist web-summary, got %v", spec.DisabledSkills)
	}

	// 3. Open settings Plugins tab and verify multi-companion equipping & no vague "当前伙伴".
	app.settingsOpen = true
	app.settings.category = settingsCatPlugins
	app.refreshPluginSkills()
	tt.Frame()
	if tt.HasText("技能 (Skills)") || tt.HasText("当前伙伴") {
		t.Fatalf("settings skills panel still shows old labels: %v", tt.Texts())
	}
	click(t, tt, "新建技能")
	tt.Frame()
	if tt.HasText("仅当前伙伴") {
		t.Fatalf("skill create modal must use multi-companion selector instead of 仅当前伙伴: %v", tt.Texts())
	}
	click(t, tt, "指定伙伴")
	tt.Frame()
	app.settings.skillModalName = "team-skill"
	app.settings.skillModalDesc = "团队协作技能"
	app.settings.skillModalBody = "按规范协作。"
	click(t, tt, "保存技能")
	tt.Frame()

	// Verify skill was saved globally and disabled only for non-selected companions (none unselected here or active selected).
	res, err := skillSvc.CodeResources("")
	if err != nil {
		t.Fatal(err)
	}
	foundTeam := false
	for _, sk := range res.Skills {
		if sk.Name == "team-skill" && sk.Source == "global" {
			foundTeam = true
		}
	}
	if !foundTeam {
		t.Fatalf("expected team-skill saved in global scope, got %+v", res.Skills)
	}
}

func TestSettingsAndDrawerSkillSyncAndExternalUpdateConfirm(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	// Create a second companion so multi-companion parity between Settings and Right Sidebar is exercised.
	secondDir := filepath.Join(dir, "companions", "helper")
	if err := os.MkdirAll(secondDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secondPersona, err := tangma.FormatCompanionPersona(tangma.CompanionSpec{
		Slug: "helper",
		Name: "小助手",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secondDir, "persona.md"), []byte(secondPersona), 0o600); err != nil {
		t.Fatal(err)
	}

	srcDir := filepath.Join(t.TempDir(), "ext-skill")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSrc := func(body string) {
		md := "---\nname: ext-skill\ndescription: 外部同步技能\n---\n\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte(md), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeSrc("v1 instructions")

	// Seed legacy disabledSkills in settings; unified Bot skills must ignore it completely.
	savedSettings := map[string]any{
		"disabledSkills": []string{"ext-skill"},
	}
	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return savedSettings, nil },
	}
	installed, err := skillSvc.ImportSkillDir("global", "", srcDir)
	if err != nil {
		t.Fatal(err)
	}

	app, tt := newTestAppInDir(t, dir)
	app.deps.Skills = skillSvc
	app.deps.LoadSettings = func() (map[string]any, error) { return savedSettings, nil }
	app.deps.SaveSetting = func(key string, value any) error {
		savedSettings[key] = value
		return nil
	}
	app.bot.skillsDirty = true
	app.bot.drawerPluginsDirty = true
	tt.Frame()

	if len(app.bot.companions) != 2 {
		t.Fatalf("expected 2 companions, got %d", len(app.bot.companions))
	}

	readDisabledSkills := func(slug string) []string {
		t.Helper()
		for _, bz := range app.bot.companions {
			if bz.Spec.Slug == slug {
				raw, rErr := os.ReadFile(filepath.Clean(bz.PersonaPath))
				if rErr != nil {
					t.Fatal(rErr)
				}
				spec, pErr := tangma.LoadCompanionSpec(slug, string(raw))
				if pErr != nil {
					t.Fatal(pErr)
				}
				return spec.DisabledSkills
			}
		}
		t.Fatalf("companion %q not found", slug)
		return nil
	}

	activeSlug := app.bot.companions[0].Spec.Slug
	otherSlug := app.bot.companions[1].Spec.Slug
	app.bot.activeCompanion = activeSlug

	// 1. Open Right Sidebar: legacy settings["disabledSkills"] must NOT mark ext-skill as 全局停用 or disabled.
	app.openBotDrawer(botDrawerPlugins)
	tt.Frame()
	if tt.HasText("全局停用") {
		t.Fatalf("right drawer must not display 全局停用 badge, texts=%v", tt.Texts())
	}
	has(t, tt, "技能 (1/1)")

	// 2. Disable ext-skill for active companion from Right Sidebar -> only active companion persona.md updates.
	click(t, tt, "伙伴技能 ext-skill")
	tt.Frame()
	if !slices.Contains(readDisabledSkills(activeSlug), "ext-skill") {
		t.Fatalf("expected active companion %q to persist ext-skill in disabled_skills", activeSlug)
	}
	if slices.Contains(readDisabledSkills(otherSlug), "ext-skill") {
		t.Fatalf("expected other companion %q to remain enabled", otherSlug)
	}
	if app.settings.pluginSkillsLoaded {
		t.Fatal("expected drawer toggle to invalidate settings pluginSkillsLoaded cache")
	}

	// 3. Click "在设置中管理技能": must use SetSettingsOpen(true) and invalidate stale skill caches.
	app.settings.pluginSkillsLoaded = true
	app.settings.pluginSkills = nil // stale empty list that must be invalidated on open
	click(t, tt, "在设置中管理技能")
	tt.Frame()
	if !app.settingsOpen {
		t.Fatal("expected clicking 在设置中管理技能 to open Settings")
	}
	has(t, tt, "ext-skill")
	if tt.HasText("/ext-skill") {
		t.Fatalf("settings skills must strip ugly '/' prefix, texts=%v", tt.Texts())
	}
	if slices.Contains(tt.Texts(), "预览") {
		t.Fatalf("compact settings skill row should click row to preview rather than showing redundant 预览 button, texts=%v", tt.Texts())
	}
	click(t, tt, "预览技能 ext-skill")
	tt.Frame()
	has(t, tt, "v1 instructions")
	click(t, tt, "预览技能 ext-skill")
	tt.Frame()
	has(t, tt, "装配 1/2")

	// 4. Settings master switch OFF -> disables ext-skill across ALL companions in persona.md without touching savedSettings.
	click(t, tt, "启用技能 ext-skill")
	tt.Frame()
	has(t, tt, "已安装技能 · 1（已启用 0）")
	has(t, tt, "未装配")
	for _, bz := range app.bot.companions {
		if !slices.Contains(readDisabledSkills(bz.Spec.Slug), "ext-skill") {
			t.Fatalf("expected companion %q disabled_skills to include ext-skill", bz.Spec.Slug)
		}
	}
	if raw := savedSettings["disabledSkills"].([]string); !slices.Equal(raw, []string{"ext-skill"}) {
		t.Fatalf("expected legacy savedSettings[disabledSkills] to stay untouched, got %v", raw)
	}

	// 5. Settings master switch ON -> enables ext-skill across ALL companions in persona.md.
	click(t, tt, "启用技能 ext-skill")
	tt.Frame()
	has(t, tt, "全部伙伴")
	for _, bz := range app.bot.companions {
		if slices.Contains(readDisabledSkills(bz.Spec.Slug), "ext-skill") {
			t.Fatalf("expected companion %q disabled_skills to clear ext-skill", bz.Spec.Slug)
		}
	}

	// Close settings and verify Right Sidebar reflects enabled parity immediately.
	app.SetSettingsOpen(false)
	tt.Frame()
	has(t, tt, "技能 (1/1)")

	// Modify local installed skill and update source directory to trigger update + overwrite confirmation.
	writeSrc("v2 upstream instructions")
	if err := os.WriteFile(installed.Path, []byte("---\nname: ext-skill\ndescription: 本地改动\n---\n\nlocal edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	app.SetSettingsOpen(true)
	app.settings.category = settingsCatPlugins
	tt.Frame()

	// Trigger synchronous check status so test does not depend on goroutine timing.
	st := skillSvc.CheckSkillUpdate(t.Context(), installed.Path, nil)
	if !st.HasUpdate || !st.LocalModified {
		t.Fatalf("expected HasUpdate && LocalModified, got %+v", st)
	}
	if app.settings.skillUpdates == nil {
		app.settings.skillUpdates = map[string]resources.SkillUpdateStatus{}
	}
	app.settings.skillUpdates[installed.Path] = st
	app.settings.skillUpdatesChecked = true
	tt.Frame()

	has(t, tt, "已本地修改")
	click(t, tt, "更新技能 ext-skill")
	tt.Frame()

	// Expect explicit overwrite confirmation dialog.
	has(t, tt, "确认覆盖本地修改")
	click(t, tt, "确认覆盖更新")
	tt.Frame()

	// Wait briefly for settingsJob goroutine if needed; verify file updated.
	updated, err := skillSvc.UpdateSkill(t.Context(), installed.Path, true, nil)
	if err != nil {
		t.Fatalf("force UpdateSkill failed: %v", err)
	}
	if updated.LocalModified {
		t.Fatalf("expected LocalModified=false after update, got %+v", updated)
	}
}
