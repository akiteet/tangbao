package resources

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/cgi"
	"net/http/httptest"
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

func TestImportSkillDirAndURLAndCompanionScope(t *testing.T) {
	svc := newTestService(t)

	// Local directory import into a specific Companion.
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
	companionSkill, err := svc.ImportSkillDir("companion", "coder", srcDir)
	if err != nil {
		t.Fatal(err)
	}
	if companionSkill.Source != "companion" {
		t.Fatalf("expected companion source, got %q", companionSkill.Source)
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

	// Verify Companion resource scanning and per-Companion disabled filtering ignore legacy global disabledSkills.
	svc.Settings = func() (map[string]any, error) {
		return map[string]any{"disabledSkills": []string{"raw-md-skill", "local-helper"}}, nil
	}
	res, err := svc.CodeResourcesForCompanion("", "coder")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Skills) != 3 {
		t.Fatalf("expected 3 skills for companion coder (1 companion + 2 global), got %d", len(res.Skills))
	}
	for _, sk := range res.Skills {
		if sk.Disabled {
			t.Fatalf("expected CodeResourcesForCompanion to ignore global disabledSkills, got Disabled=true on %+v", sk)
		}
	}
	filtered := FilterCodeResources(res, []string{"Remote-Zip-Skill"})
	if len(filtered.Skills) != 2 {
		t.Fatalf("expected 2 skills after case-insensitive filtering disabled skill, got %d", len(filtered.Skills))
	}
	if _, _, err := svc.GetSkillContentForCompanion("", "coder", "remote-zip-skill", []string{"remote-zip-skill"}); err == nil || !strings.Contains(err.Error(), "disabled for this companion") {
		t.Fatalf("expected distinct disabled error, got %v", err)
	}
	if _, _, err := svc.GetSkillContentForCompanion("", "coder", "nonexistent-skill", []string{"remote-zip-skill"}); err == nil || !strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected distinct not-found error, got %v", err)
	}
	// Leading '/' and case-insensitive lookup work even if skill is listed in legacy global disabledSkills.
	content, path, err := svc.GetSkillContentForCompanion("", "coder", " /LOCAL-HELPER ", []string{"remote-zip-skill"})
	if err != nil || !strings.Contains(content, "请按步骤执行") || path == "" {
		t.Fatalf("expected companion skill content via slash/case-insensitive lookup, got err=%v path=%q", err, path)
	}
	if rawContent, _, err := svc.GetSkillContentForCompanion("", "coder", "/Raw-MD-Skill", nil); err != nil || !strings.Contains(rawContent, "检查要点") {
		t.Fatalf("expected global disabledSkills to not block companion skill load, got err=%v", err)
	}
	if mdSkill.GitHubOwner != "acme" || mdSkill.SourceURL != "https://github.com/acme/skills/blob/main/review/SKILL.md" {
		t.Fatalf("expected GitHub owner metadata persisted on ImportSkillFromURL, got %+v", mdSkill)
	}

	allRes, err := svc.CodeResourcesAllCompanions("", []string{"coder"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range allRes.Skills {
		if sk.Disabled {
			t.Fatalf("expected CodeResourcesAllCompanions to ignore legacy global disabledSkills, got Disabled=true on %+v", sk)
		}
	}
	var foundRaw, foundCompanion bool
	for _, sk := range allRes.Skills {
		if sk.Name == "raw-md-skill" && sk.GitHubOwner == "acme" {
			foundRaw = true
		}
		if sk.Name == "local-helper" && sk.Source == "companion" && sk.OwnerCompanion == "coder" {
			foundCompanion = true
		}
	}
	if !foundRaw || !foundCompanion {
		t.Fatalf("CodeResourcesAllCompanions missing expected metadata: raw=%v companion=%v skills=%+v", foundRaw, foundCompanion, allRes.Skills)
	}
}

func TestExtractGitHubOwner(t *testing.T) {
	cases := map[string]string{
		"https://github.com/anthropics/skills/tree/main/pdf":               "anthropics",
		"https://raw.githubusercontent.com/obra/superpowers/main/SKILL.md": "obra",
		"https://github.com/topics/ai":                                     "",
		"https://example.com/owner/repo":                                   "",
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

	// 4. PromoteCompanionSkillToGlobal moves legacy companion skill to global with metadata intact.
	companionSrc := filepath.Join(t.TempDir(), "legacy-src")
	if err := os.MkdirAll(companionSrc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(companionSrc, "SKILL.md"), []byte("---\nname: legacy-companion\ndescription: legacy\n---\n\nbody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	legacySk, err := svc.ImportSkillDir("companion", "coder", companionSrc)
	if err != nil {
		t.Fatal(err)
	}
	promoted, err := svc.PromoteCompanionSkillToGlobal(legacySk.Path)
	if err != nil {
		t.Fatal(err)
	}
	if promoted.Source != "global" || promoted.SourceType != "local-dir" {
		t.Fatalf("unexpected promoted skill: %+v", promoted)
	}
	if _, err := os.Stat(legacySk.Path); !os.IsNotExist(err) {
		t.Fatalf("expected legacy companion skill path removed, stat err=%v", err)
	}
}

func TestGitRepoSkillInstallCheckAndUpdate(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}
	execPathOut, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git --exec-path unavailable")
	}
	httpBackend := filepath.Join(strings.TrimSpace(string(execPathOut)), "git-http-backend")
	if _, err := os.Stat(httpBackend); err != nil {
		if _, exeErr := os.Stat(httpBackend + ".exe"); exeErr != nil {
			t.Skip("git-http-backend unavailable")
		}
		httpBackend += ".exe"
	}

	ctx := context.Background()
	httpRoot := t.TempDir()
	workRepo := filepath.Join(httpRoot, "skill-repo")
	if err := os.MkdirAll(workRepo, 0o755); err != nil {
		t.Fatal(err)
	}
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
	runGit(workRepo, "config", "http.uploadpack", "true")
	if err := os.WriteFile(filepath.Join(workRepo, "SKILL.md"), []byte("---\nname: git-skill\ndescription: git v1\n---\n\nv1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(workRepo, "add", ".")
	runGit(workRepo, "commit", "-m", "v1")

	srv := httptest.NewServer(&cgi.Handler{
		Path: httpBackend,
		Env: []string{
			"GIT_PROJECT_ROOT=" + filepath.ToSlash(httpRoot),
			"GIT_HTTP_EXPORT_ALL=1",
		},
	})
	defer srv.Close()

	svc := newTestService(t)
	repoURL := srv.URL + "/skill-repo"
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

func TestGitSkillInjectionAndSchemeRejection(t *testing.T) {
	ctx := context.Background()
	badURLs := []string{
		"",
		"file:///etc/passwd",
		"ext::sh -c calc",
		"fd::17",
		"--upload-pack=calc",
		"-u evil",
		"git@-host:repo.git",
		"git@host:-repo.git",
		"ftp://example.com/repo.git",
	}
	for _, bad := range badURLs {
		if err := gitShallowClone(ctx, bad, "", t.TempDir()); err == nil {
			t.Fatalf("gitShallowClone unexpectedly accepted URL %q", bad)
		}
		if _, err := gitRemoteHeadSHA(ctx, bad, "HEAD"); err == nil {
			t.Fatalf("gitRemoteHeadSHA unexpectedly accepted URL %q", bad)
		}
	}
	for _, good := range []string{"https://github.com/acme/repo.git", "ssh://git@github.com/acme/repo.git", "git@github.com:acme/repo.git"} {
		if _, err := validateGitRepoURL(good); err != nil {
			t.Fatalf("validateGitRepoURL(%q) unexpectedly failed: %v", good, err)
		}
	}
	for _, badRef := range []string{"-evil", "--config=a=b", "main..evil", "HEAD@{0}"} {
		if err := gitShallowClone(ctx, "https://github.com/acme/repo.git", badRef, t.TempDir()); err == nil {
			t.Fatalf("gitShallowClone unexpectedly accepted ref %q", badRef)
		}
		if _, err := gitRemoteHeadSHA(ctx, "https://github.com/acme/repo.git", badRef); err == nil {
			t.Fatalf("gitRemoteHeadSHA unexpectedly accepted ref %q", badRef)
		}
	}
}

func TestDeleteSkillSymlinkEscapeAndArbitraryTangbaoDirRejected(t *testing.T) {
	svc := newTestService(t)

	// 1. Arbitrary <dir>/.tangbao/skills/<name>/SKILL.md outside svc.Dir MUST be rejected and untouched.
	outsideProject := t.TempDir()
	outsideSkillDir := filepath.Join(outsideProject, ".tangbao", "skills", "outside-skill")
	if err := os.MkdirAll(outsideSkillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideSkillMD := filepath.Join(outsideSkillDir, "SKILL.md")
	if err := os.WriteFile(outsideSkillMD, []byte("---\nname: outside-skill\ndescription: keep me\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteSkill(outsideSkillMD); err == nil {
		t.Fatalf("DeleteSkill unexpectedly succeeded on arbitrary .tangbao directory")
	}
	if _, err := os.Stat(outsideSkillMD); err != nil {
		t.Fatalf("arbitrary .tangbao skill was deleted or altered: %v", err)
	}

	// 2. Symlink inside svc.Dir/skills pointing outside svc.Dir MUST be rejected without deleting target.
	victimDir := t.TempDir()
	victimMD := filepath.Join(victimDir, "SKILL.md")
	if err := os.WriteFile(victimMD, []byte("---\nname: victim\ndescription: do not delete\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	skillsRoot := filepath.Join(svc.Dir, "skills")
	if err := os.MkdirAll(skillsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkDir := filepath.Join(skillsRoot, "linked-skill")
	if err := os.Symlink(victimDir, symlinkDir); err != nil {
		t.Skipf("symlink creation unsupported in this environment: %v", err)
	}
	if err := svc.DeleteSkill(filepath.Join(symlinkDir, "SKILL.md")); err == nil {
		t.Fatalf("DeleteSkill unexpectedly followed symlink escaping svc.Dir")
	}
	if _, err := os.Stat(victimMD); err != nil {
		t.Fatalf("victim target outside svc.Dir was deleted via symlink: %v", err)
	}
}

func TestSkillZipBombLimitsEnforced(t *testing.T) {
	svc := newTestService(t)

	// 1. Too many entries (> maxSkillZipEntries = 512).
	many := make(map[string]string, maxSkillZipEntries+2)
	many["SKILL.md"] = "---\nname: bomb-entries\ndescription: many files\n---\n"
	for i := 0; i < maxSkillZipEntries+1; i++ {
		many[fmt.Sprintf("files/f-%04d.txt", i)] = "x"
	}
	if _, err := svc.importSkillZipBytes("global", "", makeZipBytes(t, many)); err == nil || !strings.Contains(err.Error(), "entry count") {
		t.Fatalf("expected entry count limit error, got %v", err)
	}

	// 2. Single file exceeding maxSkillZipFileBytes (10 MiB).
	oversized := bytes.Repeat([]byte("A"), maxSkillZipFileBytes+1)
	if _, err := svc.importSkillZipBytes("global", "", makeZipBytes(t, map[string]string{
		"SKILL.md": "---\nname: bomb-single\ndescription: big file\n---\n",
		"huge.txt": string(oversized),
	})); err == nil || !strings.Contains(err.Error(), "maximum file size") {
		t.Fatalf("expected single file size limit error, got %v", err)
	}

	// 3. Aggregate extracted bytes exceeding maxSkillZipTotalBytes (50 MiB) across valid-sized files.
	chunk := string(bytes.Repeat([]byte("B"), 9<<20)) // 9 MiB each (< 10 MiB single limit, 6*9 = 54 MiB > 50 MiB total)
	agg := map[string]string{
		"SKILL.md": "---\nname: bomb-total\ndescription: big total\n---\n",
	}
	for i := 0; i < 6; i++ {
		agg[fmt.Sprintf("part-%d.bin", i)] = chunk
	}
	if _, err := svc.importSkillZipBytes("global", "", makeZipBytes(t, agg)); err == nil || !strings.Contains(err.Error(), "total extracted size") {
		t.Fatalf("expected total extracted size limit error, got %v", err)
	}
}
