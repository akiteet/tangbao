package main

import (
 "archive/zip"
 "errors"
 "os"
 "path/filepath"
 "strconv"
 "strings"
 "testing"
)

func resourceFile(t *testing.T, path, text string) {
 t.Helper(); if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil { t.Fatal(err) }; if err := os.WriteFile(path, []byte(text), 0600); err != nil { t.Fatal(err) }
}

func TestCodeResourcesAndPrompt(t *testing.T) {
 home, dir, project := t.TempDir(), t.TempDir(), t.TempDir()
 t.Setenv("HOME", home); t.Setenv("USERPROFILE", home)
 resourceFile(t, filepath.Join(dir, "skills", "a", "SKILL.md"), "---\nname: alpha\ndescription: 'global skill'\n---\nbody")
 resourceFile(t, filepath.Join(home, ".agents", "skills", "external", "SKILL.md"), "---\nname: external\ndescription: external skill\n---\n")
 resourceFile(t, filepath.Join(project, ".agents", "skills", "duplicate", "SKILL.md"), "---\nname: alpha\ndescription: project duplicate\n---\n")
 resourceFile(t, filepath.Join(project, ".tangbao", "skills", "nested", "hidden", "SKILL.md"), "---\nname: hidden\ndescription: >-\n  do not invoke\n---\n")
 resourceFile(t, filepath.Join(project, ".agents", "skills", "empty", "SKILL.md"), "---\nname: empty\n---\n")
 resourceFile(t, filepath.Join(project, ".tangbao", "skills", "bad", "SKILL.md"), "---\ninvalid\n---\n")
 resourceFile(t, filepath.Join(project, ".tangbao", "skills", "empty", "SKILL.md"), "---\nname: empty\n---\n")
 resourceFile(t, filepath.Join(dir, "prompts", "review.md"), "---\ndescription: Review changes\nargument-hint: '[file]'\n---\nReview $1\n")
 resourceFile(t, filepath.Join(project, "AGENT.md"), "legacy")
 resourceFile(t, filepath.Join(project, "AGENTS.md"), "preferred")
 s := &EngineService{state:&StateService{dir:dir}}
 if _, err := s.state.Save(State{Settings: map[string]any{"disabledSkills": []string{"hidden"}}}); err != nil { t.Fatal(err) }
 resources, err := s.CodeResources(project); if err != nil { t.Fatal(err) }
 if len(resources.Skills) != 2 || resources.Skills[0].Description != "global skill" || !resources.Skills[1].Disabled { t.Fatalf("skills: %#v", resources.Skills) }
 if len(resources.Prompts) != 1 || resources.Prompts[0].ArgumentHint != "[file]" || resources.Prompts[0].Body != "Review $1\n" { t.Fatalf("prompts: %#v", resources.Prompts) }
 instructions, err := readProjectInstructions(project); if err != nil || instructions != "preferred" { t.Fatalf("instructions: %q %v", instructions, err) }
 prompt := composeCodePrompt("global", instructions, resources)
 for _, part := range []string{project, "git_status", "alpha", resources.Skills[0].Path, "preferred", "global"} { if !strings.Contains(prompt, part) { t.Fatalf("missing %q", part) } }
 if strings.Contains(prompt, "hidden") || strings.Contains(prompt, "legacy") || strings.Contains(prompt, "external") || strings.Contains(prompt, "project duplicate") { t.Fatal("disabled or external resources exposed") }
 if !(strings.Index(prompt, "global") < strings.Index(prompt, "preferred") && strings.Index(prompt, "preferred") < strings.Index(prompt, "## 可用技能")) { t.Fatal("incorrect prompt layer order") }
}

func TestGetSkillContent(t *testing.T) {
	home, dir, project := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	const content = "---\nname: alpha\ndescription: skill\n---\nfull skill body\n"
	resourceFile(t, filepath.Join(dir, "skills", "alpha", "SKILL.md"), content)
	service := &EngineService{state: &StateService{dir: dir}}
	got, err := service.GetSkillContent(project, "alpha")
	if err != nil || got != content {
		t.Fatalf("skill content = %q, %v; want %q", got, err, content)
	}
	if _, err := service.GetSkillContent(project, "../alpha"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown skill error = %v", err)
	}
}

func skillArchive(t *testing.T, entries map[string]string) string {
 t.Helper()
 file, err := os.Create(filepath.Join(t.TempDir(), "skill.zip")); if err != nil { t.Fatal(err) }
 writer := zip.NewWriter(file)
 for name, content := range entries {
  entry, err := writer.Create(name); if err != nil { t.Fatal(err) }
  if _, err := entry.Write([]byte(content)); err != nil { t.Fatal(err) }
 }
 if err := writer.Close(); err != nil { t.Fatal(err) }; if err := file.Close(); err != nil { t.Fatal(err) }
 return file.Name()
}

func TestImportSkill(t *testing.T) {
 const content = "---\nname: review-code\ndescription: Review code\ndisable-model-invocation: true\n---\nbody\n"
 for _, scope := range []string{"global", "project"} {
  for _, prefix := range []string{"", "folder/"} {
   t.Run(scope+"/"+prefix, func(t *testing.T) {
    dir, project := t.TempDir(), t.TempDir()
    service := &EngineService{state: &StateService{dir: dir}}
    projectPath, skillsDir := "", filepath.Join(dir, "skills")
    if scope == "project" { projectPath = project; skillsDir = filepath.Join(project, ".tangbao", "skills") }
    archive := skillArchive(t, map[string]string{prefix+"SKILL.md": content, prefix+"scripts/check.txt": "nested content"})
    skill, err := service.ImportSkill(projectPath, scope, archive); if err != nil { t.Fatal(err) }
    if skill.Name != "review-code" || skill.Description != "Review code" || skill.Path != filepath.Join(skillsDir, "review-code", "SKILL.md") || skill.Source != scope || skill.Disabled || !skill.DisableModelInvocation { t.Fatalf("imported skill: %#v", skill) }
    for path, expected := range map[string]string{"SKILL.md": content, filepath.Join("scripts", "check.txt"): "nested content"} {
     data, err := os.ReadFile(filepath.Join(skillsDir, "review-code", path)); if err != nil || string(data) != expected { t.Fatalf("extracted %s: %q, %v", path, data, err) }
    }
    if _, err := service.ImportSkill(projectPath, scope, archive); err == nil { t.Fatal("duplicate import accepted") }
    data, err := os.ReadFile(skill.Path); if err != nil || string(data) != content { t.Fatalf("duplicate changed original: %q, %v", data, err) }
   })
  }
 }
}

func TestImportSkillValidation(t *testing.T) {
 service := &EngineService{state: &StateService{dir: t.TempDir()}}
 valid := "---\nname: valid\ndescription: valid\n---\n"
 for name, entries := range map[string]map[string]string{
  "missing": {"other": "x"},
  "multiple": {"SKILL.md": valid, "other/SKILL.md": valid},
  "deep": {"one/two/SKILL.md": valid},
  "traversal": {"SKILL.md": valid, "../escape": "bad"},
  "absolute": {"SKILL.md": valid, "/escape": "bad"},
  "windows traversal": {"SKILL.md": valid, `..\escape`: "bad"},
 } {
  t.Run(name, func(t *testing.T) { if _, err := service.ImportSkill("", "global", skillArchive(t, entries)); err == nil { t.Fatal("invalid archive accepted") } })
 }
 for _, name := range []string{"", "Uppercase", "two words", "under_score", "-prefix", "suffix-", "double--dash", "../escape", "你好", strings.Repeat("a", 65)} {
  archive := skillArchive(t, map[string]string{"SKILL.md": "---\nname: "+name+"\ndescription: valid\n---\n"})
  if _, err := service.ImportSkill("", "global", archive); err == nil { t.Fatalf("invalid name %q accepted", name) }
 }
 if _, err := service.ImportSkill("", "global", skillArchive(t, map[string]string{"SKILL.md": "---\nname: valid\ndescription: ''\n---\n"})); err == nil { t.Fatal("empty description accepted") }
 archive := skillArchive(t, map[string]string{"SKILL.md": valid})
 for _, scope := range []string{"", "GLOBAL", "external"} { if _, err := service.ImportSkill("", scope, archive); err == nil { t.Fatalf("invalid scope %q accepted", scope) } }
 if _, err := service.ImportSkill("", "project", archive); err == nil { t.Fatal("missing project accepted") }
 if _, err := service.ImportSkill(filepath.Join(t.TempDir(), "missing"), "project", archive); err == nil { t.Fatal("nonexistent project accepted") }
 if _, err := service.ImportSkill("", "global", t.TempDir()); err == nil { t.Fatal("non-zip accepted") }
}

func TestImportSkillRejectsSymlink(t *testing.T) {
 file, err := os.Create(filepath.Join(t.TempDir(), "link.zip")); if err != nil { t.Fatal(err) }
 writer := zip.NewWriter(file)
 entry, err := writer.Create("SKILL.md"); if err != nil { t.Fatal(err) }
 if _, err := entry.Write([]byte("---\nname: linked\ndescription: valid\n---\n")); err != nil { t.Fatal(err) }
 header := &zip.FileHeader{Name: "link"}; header.SetMode(os.ModeSymlink | 0777)
 if _, err := writer.CreateHeader(header); err != nil { t.Fatal(err) }
 if err := writer.Close(); err != nil { t.Fatal(err) }; if err := file.Close(); err != nil { t.Fatal(err) }
 state := t.TempDir(); service := &EngineService{state: &StateService{dir: state}}
 if _, err := service.ImportSkill("", "global", file.Name()); err == nil { t.Fatal("symlink accepted") }
 if _, err := os.Stat(filepath.Join(state, "skills", "linked")); !os.IsNotExist(err) { t.Fatalf("partial import remains: %v", err) }
}

func TestCodeResourcesCreatesSkillDirectories(t *testing.T) {
 dir, project := filepath.Join(t.TempDir(), "state"), t.TempDir()
 service := &EngineService{state: &StateService{dir: dir}}
 resources, err := service.CodeResources(project); if err != nil { t.Fatal(err) }
 if len(resources.Skills) != 0 || resources.Cwd != project { t.Fatalf("unexpected resources: %#v", resources) }
 for _, path := range []string{filepath.Join(dir, "skills"), filepath.Join(project, ".tangbao", "skills")} {
  info, err := os.Stat(path); if err != nil { t.Fatal(err) }; if !info.IsDir() { t.Fatalf("skill root is not a directory: %s", path) }
 }
}

func TestSkillDirectoryCreationErrors(t *testing.T) {
 for _, scope := range []string{"global", "project"} {
  t.Run(scope, func(t *testing.T) {
   dir, project := t.TempDir(), t.TempDir()
   service := &EngineService{state: &StateService{dir: dir}}
   path := filepath.Join(dir, "skills"); if scope == "project" { path = filepath.Join(project, ".tangbao", "skills") }
   resourceFile(t, path, "not a directory")
   if _, err := service.CodeResources(project); err == nil { t.Fatal("resource loading ignored skill directory creation error") }
   source := t.TempDir(); resourceFile(t, filepath.Join(source, "SKILL.md"), "---\nname: valid\ndescription: valid\n---\n")
   if _, err := service.ImportSkill(project, scope, source); err == nil { t.Fatal("skill import ignored directory creation error") }
   data, err := os.ReadFile(path); if err != nil || string(data) != "not a directory" { t.Fatalf("blocking file changed: %q, %v", data, err) }
  })
 }
}

func TestCodeResourcesExistingDirectoriesDoNotCreate(t *testing.T) {
 dir, project := t.TempDir(), t.TempDir()
 service := &EngineService{state: &StateService{dir: dir}}
 if _, err := service.CodeResources(project); err != nil { t.Fatal(err) }
 for _, path := range []string{filepath.Join(dir, "skills"), filepath.Join(project, ".tangbao", "skills")} {
  calls := 0
  err := ensureCodeResourceDirectory(path, func(string, os.FileMode) error { calls++; return os.ErrPermission })
  if err != nil || calls != 0 { t.Fatalf("existing directory %q: mkdir calls=%d, error=%v", path, calls, err) }
 }
 resourceFile(t, filepath.Join(project, ".tangbao", "skills", "example", "SKILL.md"), "---\nname: example\ndescription: existing project skill\n---\n")
 resources, err := service.CodeResources(project)
 if err != nil { t.Fatal(err) }
 if len(resources.Skills) != 1 || resources.Skills[0].Name != "example" || resources.Skills[0].Source != "project" { t.Fatalf("repeated discovery lost project skills: %#v", resources.Skills) }
}

func TestCodeResourcesDirectoryCreationAndPermissionError(t *testing.T) {
 for _, denied := range []bool{false, true} {
  t.Run(map[bool]string{false: "create", true: "permission"}[denied], func(t *testing.T) {
   path := filepath.Join(t.TempDir(), ".tangbao", "skills")
   calls := 0
   mkdirAll := func(path string, mode os.FileMode) error {
    calls++
    if denied { return &os.PathError{Op: "mkdir", Path: path, Err: os.ErrPermission} }
    return os.MkdirAll(path, mode)
   }
   err := ensureCodeResourceDirectory(path, mkdirAll)
   if calls != 1 { t.Fatalf("missing directory mkdir calls=%d", calls) }
   if denied {
    if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "create skill directory") { t.Fatalf("unclear permission error: %v", err) }
    if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) { t.Fatalf("permission failure changed directory: %v", statErr) }
    return
   }
   if err != nil { t.Fatal(err) }
   info, err := os.Stat(path)
   if err != nil || !info.IsDir() { t.Fatalf("directory not created: %v", err) }
   if err := ensureCodeResourceDirectory(path, mkdirAll); err != nil || calls != 1 { t.Fatalf("repeated creation calls=%d, error=%v", calls, err) }
  })
 }
}

func TestCodeResourcesRejectsNonDirectory(t *testing.T) {
 dir, project := t.TempDir(), t.TempDir()
 path := filepath.Join(project, ".tangbao", "skills")
 resourceFile(t, path, "not a directory")
 _, err := (&EngineService{state: &StateService{dir: dir}}).CodeResources(project)
 if !errors.Is(err, os.ErrExist) || !strings.Contains(err.Error(), strconv.Quote(path)) { t.Fatalf("unclear project skill directory error: %v", err) }
 data, err := os.ReadFile(path)
 if err != nil || string(data) != "not a directory" { t.Fatalf("blocking file changed: %q, %v", data, err) }
}
