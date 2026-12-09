package resources

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	return &Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
		ResolveProjectPath: func(project string) (string, error) {
			return project, nil
		},
	}
}

func makeZipBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSaveEditDeleteAndDisabledSkillsFormats(t *testing.T) {
	svc := newTestService(t)

	saved, err := svc.SaveSkill("global", "", "web-summary", "摘要技能", "# Initial Body", false)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Name != "web-summary" || saved.Source != "global" {
		t.Fatalf("unexpected saved skill: %+v", saved)
	}
	if _, err := svc.SaveSkill("global", "", "web-summary", "重复", "# Dup", false); err == nil {
		t.Fatal("expected duplicate save without overwrite to fail")
	}

	// Edit existing skill with overwrite=true.
	updated, err := svc.SaveSkill("global", "", "web-summary", "更新后的摘要技能", "# New Body", true)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := ReadSkillDocument(updated.Path)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Description != "更新后的摘要技能" || !strings.Contains(doc.Body, "# New Body") {
		t.Fatalf("unexpected edited skill document: %+v", doc)
	}

	// Verify disabledSkills parses both []string (in-memory) and []any (JSON).
	for _, rawDisabled := range []any{[]string{"web-summary"}, []any{"web-summary"}} {
		svc.Settings = func() (map[string]any, error) {
			return map[string]any{"disabledSkills": rawDisabled}, nil
		}
		res, err := svc.CodeResources("")
		if err != nil || len(res.Skills) != 1 || !res.Skills[0].Disabled {
			t.Fatalf("expected disabled=true for %T, got %+v err=%v", rawDisabled, res.Skills, err)
		}
	}

	// Delete skill.
	if err := svc.DeleteSkill(updated.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(updated.Path); !os.IsNotExist(err) {
		t.Fatalf("expected deleted skill to be removed, stat err=%v", err)
	}
}

func TestImportSkillDirAndURLAndBaoziScope(t *testing.T) {
	svc := newTestService(t)

	// Local directory import into a specific Baozi.
	srcDir := filepath.Join(t.TempDir(), "local-skill")
	if err := os.MkdirAll(filepath.Join(srcDir, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte("---\nname: local-helper\ndescription: 本地目录导入技能\n---\n\n请按步骤执行。\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "scripts", "run.txt"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	baoziSkill, err := svc.ImportSkillDir("baozi", "coder", srcDir)
	if err != nil {
		t.Fatal(err)
	}
	if baoziSkill.Source != "baozi" {
		t.Fatalf("expected baozi source, got %q", baoziSkill.Source)
	}

	// URL import (.zip).
	zipPayload := makeZipBytes(t, map[string]string{
		"bundle/SKILL.md":  "---\nname: remote-zip-skill\ndescription: ZIP 远程技能\n---\n\n内容正文。\n",
		"bundle/notes.txt": "extra",
	})
	zipSkill, err := svc.ImportSkillFromURL(context.Background(), "global", "", "https://example.com/skills/remote-zip-skill.zip", func(_ context.Context, _ string) ([]byte, error) {
		return zipPayload, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if zipSkill.Name != "remote-zip-skill" {
		t.Fatalf("unexpected zip skill: %+v", zipSkill)
	}

	// URL import (GitHub blob -> raw SKILL.md).
	var requestedURL string
	mdSkill, err := svc.ImportSkillFromURL(context.Background(), "global", "", "https://github.com/acme/skills/blob/main/review/SKILL.md", func(_ context.Context, rawURL string) ([]byte, error) {
		requestedURL = rawURL
		return []byte("---\nname: raw-md-skill\ndescription: Raw MD 技能\n---\n\n检查要点。\n"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(requestedURL, "https://raw.githubusercontent.com/") || mdSkill.Name != "raw-md-skill" {
		t.Fatalf("unexpected raw md import: url=%q skill=%+v", requestedURL, mdSkill)
	}

	// Verify Baozi resource scanning and per-Baozi disabled filtering ignore legacy global disabledSkills.
	svc.Settings = func() (map[string]any, error) {
		return map[string]any{"disabledSkills": []string{"raw-md-skill", "local-helper"}}, nil
	}
	res, err := svc.CodeResourcesForBaozi("", "coder")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Skills) != 3 {
		t.Fatalf("expected 3 skills for baozi coder (1 baozi + 2 global), got %d", len(res.Skills))
	}
	for _, sk := range res.Skills {
		if sk.Disabled {
			t.Fatalf("expected CodeResourcesForBaozi to ignore global disabledSkills, got Disabled=true on %+v", sk)
		}
	}
	filtered := FilterCodeResources(res, []string{"Remote-Zip-Skill"})
	if len(filtered.Skills) != 2 {
		t.Fatalf("expected 2 skills after case-insensitive filtering disabled skill, got %d", len(filtered.Skills))
	}
	if _, _, err := svc.GetSkillContentForBaozi("", "coder", "remote-zip-skill", []string{"remote-zip-skill"}); err == nil || !strings.Contains(err.Error(), "disabled for this baozi") {
		t.Fatalf("expected distinct disabled error, got %v", err)
	}
	if _, _, err := svc.GetSkillContentForBaozi("", "coder", "nonexistent-skill", []string{"remote-zip-skill"}); err == nil || !strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected distinct not-found error, got %v", err)
	}
	// Leading '/' and case-insensitive lookup work even if skill is listed in legacy global disabledSkills.
	content, path, err := svc.GetSkillContentForBaozi("", "coder", " /LOCAL-HELPER ", []string{"remote-zip-skill"})
	if err != nil || !strings.Contains(content, "请按步骤执行") || path == "" {
		t.Fatalf("expected baozi skill content via slash/case-insensitive lookup, got err=%v path=%q", err, path)
	}
	if rawContent, _, err := svc.GetSkillContentForBaozi("", "coder", "/Raw-MD-Skill", nil); err != nil || !strings.Contains(rawContent, "检查要点") {
		t.Fatalf("expected global disabledSkills to not block baozi skill load, got err=%v", err)
	}
	if mdSkill.GitHubOwner != "acme" || mdSkill.SourceURL != "https://github.com/acme/skills/blob/main/review/SKILL.md" {
		t.Fatalf("expected GitHub owner metadata persisted on ImportSkillFromURL, got %+v", mdSkill)
	}

	allRes, err := svc.CodeResourcesAllBaozis("", []string{"coder"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range allRes.Skills {
		if sk.Disabled {
			t.Fatalf("expected CodeResourcesAllBaozis to ignore legacy global disabledSkills, got Disabled=true on %+v", sk)
		}
	}
	var foundRaw, foundBaozi bool
	for _, sk := range allRes.Skills {
		if sk.Name == "raw-md-skill" && sk.GitHubOwner == "acme" {
			foundRaw = true
		}
		if sk.Name == "local-helper" && sk.Source == "baozi" && sk.OwnerBaozi == "coder" {
			foundBaozi = true
		}
	}
	if !foundRaw || !foundBaozi {
		t.Fatalf("CodeResourcesAllBaozis missing expected metadata: raw=%v baozi=%v skills=%+v", foundRaw, foundBaozi, allRes.Skills)
	}
}

func TestExtractGitHubOwner(t *testing.T) {
	cases := map[string]string{
		"https://github.com/anthropics/skills/tree/main/pdf":              "anthropics",
		"https://raw.githubusercontent.com/obra/superpowers/main/SKILL.md": "obra",
		"https://github.com/topics/ai":                                    "",
		"https://example.com/owner/repo":                                  "",
	}
	for raw, want := range cases {
		if got := ExtractGitHubOwner(raw); got != want {
			t.Fatalf("ExtractGitHubOwner(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestExternalSkillUpdateDetectionApplyAndLocalModifyGuard(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	// 1. Raw Markdown URL update + LocalModified protection.
	remoteMD := "---\nname: remote-skill\ndescription: v1 desc\n---\n\nv1 body\n"
	fetch := func(_ context.Context, _ string) ([]byte, error) {
		return []byte(remoteMD), nil
	}
	sk, err := svc.ImportSkillFromURL(ctx, "global", "", "https://github.com/acme/skills/blob/main/SKILL.md", fetch)
	if err != nil {
		t.Fatal(err)
	}
	st := svc.CheckSkillUpdate(ctx, sk.Path, fetch)
	if !st.Updatable || st.HasUpdate || st.LocalModified {
		t.Fatalf("expected up-to-date clean skill, got %+v", st)
	}

	// Upstream changes -> CheckSkillUpdate detects HasUpdate=true.
	remoteMD = "---\nname: remote-skill\ndescription: v2 desc\n---\n\nv2 body\n"
	st = svc.CheckSkillUpdate(ctx, sk.Path, fetch)
	if !st.Updatable || !st.HasUpdate || st.LocalModified {
		t.Fatalf("expected HasUpdate=true, got %+v", st)
	}

	// Local edit -> LocalModified=true, UpdateSkill(force=false) rejects with ErrSkillLocallyModified.
	if _, err := svc.SaveSkill("global", "", "remote-skill", "local edited", "custom body", true); err != nil {
		t.Fatal(err)
	}
	st = svc.CheckSkillUpdate(ctx, sk.Path, fetch)
	if !st.LocalModified || !st.HasUpdate {
		t.Fatalf("expected LocalModified=true and HasUpdate=true, got %+v", st)
	}
	if _, err := svc.UpdateSkill(ctx, sk.Path, false, fetch); !errors.Is(err, ErrSkillLocallyModified) {
		t.Fatalf("expected ErrSkillLocallyModified, got %v", err)
	}

	// Force update applies v2 and clears LocalModified.
	updated, err := svc.UpdateSkill(ctx, sk.Path, true, fetch)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Description != "v2 desc" || updated.LocalModified {
		t.Fatalf("unexpected updated skill: %+v", updated)
	}
	doc, err := ReadSkillDocument(updated.Path)
	if err != nil || !strings.Contains(doc.Body, "v2 body") {
		t.Fatalf("expected v2 body after update, got doc=%+v err=%v", doc, err)
	}

	// 2. Local directory sync update.
	srcDir := filepath.Join(t.TempDir(), "dir-skill")
	if err := os.MkdirAll(srcDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte("---\nname: dir-skill\ndescription: dir v1\n---\n\nbody v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dirSkill, err := svc.ImportSkillDir("global", "", srcDir)
	if err != nil {
		t.Fatal(err)
	}
	if st := svc.CheckSkillUpdate(ctx, dirSkill.Path, nil); !st.Updatable || st.HasUpdate {
		t.Fatalf("expected local-dir up-to-date, got %+v", st)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte("---\nname: dir-skill\ndescription: dir v2\n---\n\nbody v2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if st := svc.CheckSkillUpdate(ctx, dirSkill.Path, nil); !st.HasUpdate {
		t.Fatalf("expected local-dir HasUpdate=true, got %+v", st)
	}
	if updatedDir, err := svc.UpdateSkill(ctx, dirSkill.Path, false, nil); err != nil || updatedDir.Description != "dir v2" {
		t.Fatalf("local-dir update failed: %+v err=%v", updatedDir, err)
	}

	// 3. Local ZIP archive sync update.
	zipPath := filepath.Join(t.TempDir(), "local-archive.zip")
	if err := os.WriteFile(zipPath, makeZipBytes(t, map[string]string{
		"SKILL.md": "---\nname: zip-sync\ndescription: zip v1\n---\n\nzip1\n",
	}), 0600); err != nil {
		t.Fatal(err)
	}
	zipSynced, err := svc.ImportSkill("", "global", zipPath)
	if err != nil {
		t.Fatal(err)
	}
	if st := svc.CheckSkillUpdate(ctx, zipSynced.Path, nil); !st.Updatable || st.HasUpdate {
		t.Fatalf("expected local-zip up-to-date, got %+v", st)
	}
	if err := os.WriteFile(zipPath, makeZipBytes(t, map[string]string{
		"SKILL.md": "---\nname: zip-sync\ndescription: zip v2\n---\n\nzip2\n",
	}), 0600); err != nil {
		t.Fatal(err)
	}
	if st := svc.CheckSkillUpdate(ctx, zipSynced.Path, nil); !st.HasUpdate {
		t.Fatalf("expected local-zip HasUpdate=true, got %+v", st)
	}
	if updatedZip, err := svc.UpdateSkill(ctx, zipSynced.Path, false, nil); err != nil || updatedZip.Description != "zip v2" {
		t.Fatalf("local-zip update failed: %+v err=%v", updatedZip, err)
	}

	// 4. PromoteBaoziSkillToGlobal moves legacy baozi skill to global with metadata intact.
	baoziSrc := filepath.Join(t.TempDir(), "legacy-src")
	if err := os.MkdirAll(baoziSrc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baoziSrc, "SKILL.md"), []byte("---\nname: legacy-baozi\ndescription: legacy\n---\n\nbody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	legacySk, err := svc.ImportSkillDir("baozi", "coder", baoziSrc)
	if err != nil {
		t.Fatal(err)
	}
	promoted, err := svc.PromoteBaoziSkillToGlobal(legacySk.Path)
	if err != nil {
		t.Fatal(err)
	}
	if promoted.Source != "global" || promoted.SourceType != "local-dir" {
		t.Fatalf("unexpected promoted skill: %+v", promoted)
	}
	if _, err := os.Stat(legacySk.Path); !os.IsNotExist(err) {
		t.Fatalf("expected legacy baozi skill path removed, stat err=%v", err)
	}
}

func TestGitRepoSkillInstallCheckAndUpdate(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}
	ctx := context.Background()
	workRepo := t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit(workRepo, "init")
	runGit(workRepo, "config", "user.email", "test@example.com")
	runGit(workRepo, "config", "user.name", "Tester")
	if err := os.WriteFile(filepath.Join(workRepo, "SKILL.md"), []byte("---\nname: git-skill\ndescription: git v1\n---\n\nv1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(workRepo, "add", ".")
	runGit(workRepo, "commit", "-m", "v1")

	svc := newTestService(t)
	// Bypass http(s) scheme check using importSkillDir+meta or file:// URL directly via gitShallowClone test.
	repoURL := "file://" + filepath.ToSlash(workRepo)
	tmpClone := t.TempDir()
	if err := gitShallowClone(ctx, repoURL, "", tmpClone); err != nil {
		t.Fatal(err)
	}
	sha1 := gitHeadSHA(ctx, tmpClone)
	sk, err := svc.importSkillDir("global", "", tmpClone, false)
	if err != nil {
		t.Fatal(err)
	}
	hash1, _ := computeSkillContentHash(sk.Dir)
	writeSkillMetaRecord(sk.Dir, skillInstallMeta{
		SourceType:    "git",
		RepoURL:       repoURL,
		CommitSHA:     sha1,
		ContentSHA256: hash1,
		InstalledAt:   nowRFC3339(),
		UpdatedAt:     nowRFC3339(),
	})

	if st := svc.CheckSkillUpdate(ctx, sk.Path, nil); !st.Updatable || st.HasUpdate {
		t.Fatalf("expected git skill up-to-date, got %+v", st)
	}

	// Commit v2 upstream.
	if err := os.WriteFile(filepath.Join(workRepo, "SKILL.md"), []byte("---\nname: git-skill\ndescription: git v2\n---\n\nv2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(workRepo, "add", ".")
	runGit(workRepo, "commit", "-m", "v2")

	if st := svc.CheckSkillUpdate(ctx, sk.Path, nil); !st.HasUpdate || st.CurrentRev == st.LatestRev {
		t.Fatalf("expected git update detected, got %+v", st)
	}
	updated, err := svc.UpdateSkill(ctx, sk.Path, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Description != "git v2" || updated.CommitSHA == sha1 {
		t.Fatalf("unexpected updated git skill: %+v", updated)
	}
}
