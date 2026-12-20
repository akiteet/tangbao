package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tangbao/internal/indexdb"
	"tangbao/internal/tangma"
)

func TestLocation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	boot, e := BootstrapDir()
	if e != nil {
		t.Fatal(e)
	}
	l, e := ReadLocation()
	if e != nil || l.DataDir != "" {
		t.Fatalf("%+v %v", l, e)
	}
	d, e := ResolveDataDir()
	if e != nil || d != boot {
		t.Fatalf("%q %v", d, e)
	}
	dest := filepath.Join(dir, "destination")
	if e = WriteLocation(dest); e != nil {
		t.Fatal(e)
	}
	l, e = ReadLocation()
	if e != nil || l.DataDir != dest {
		t.Fatalf("%+v %v", l, e)
	}
	d, e = ResolveDataDir()
	if e != nil || d != dest {
		t.Fatalf("%q %v", d, e)
	}
	if e = os.WriteFile(filepath.Join(boot, "location.json"), []byte(`{"data_dir":"relative"}`), 0600); e != nil {
		t.Fatal(e)
	}
	d, e = ResolveDataDir()
	if e != nil || d != boot {
		t.Fatalf("%q %v", d, e)
	}
	if e = WriteLocation("relative"); e == nil {
		t.Fatal("accepted relative path")
	}
}
func setup(t *testing.T) (*Migrator, string, string, *[]string) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "source")
	boot := filepath.Join(root, "bootstrap")
	target := filepath.Join(root, "target")
	for _, d := range []string{
		src,
		boot,
		filepath.Join(src, "companions", "a"),
		filepath.Join(src, "prompts"),
		filepath.Join(src, "attachments"),
		filepath.Join(src, "worktrees", "proj1"),
		filepath.Join(src, "verify-logs"),
	} {
		if e := os.MkdirAll(d, 0700); e != nil {
			t.Fatal(e)
		}
	}
	for p, v := range map[string]string{
		"USER.md":                    "hello",
		"code.db":                    "sqlite-code",
		"code.db-wal":                "wal-data",
		"code.db-shm":                "shm-data",
		"custom_acp_engines.json":    `[{"id":"my-acp"}]`,
		"builtin_acp_overrides.json": `[{"id":"codex","args":["--yolo"]}]`,
		"companions/a/persona.md":        "persona",
		"prompts/review.md":          "review",
		"attachments/img.png":        "pngbytes",
		"worktrees/proj1/wt.txt":     "wt",
		"verify-logs/run1.log":       "ok",
		"renderer.log":               "omit",
	} {
		if e := os.WriteFile(filepath.Join(src, filepath.FromSlash(p)), []byte(v), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if e := writeLocationAt(boot, src); e != nil {
		t.Fatal(e)
	}
	calls := []string{}
	m := &Migrator{Config: Config{SourceDir: src, BootstrapDir: boot, Close: func() error { calls = append(calls, "close"); return nil }, Relaunch: func() error { calls = append(calls, "relaunch"); return nil }, Quit: func() { calls = append(calls, "quit") }}}
	return m, src, target, &calls
}
func TestMigrateHappy(t *testing.T) {
	m, _, target, calls := setup(t)
	if e := m.Migrate(context.Background(), target); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(*calls, []string{"close", "relaunch", "quit"}) {
		t.Fatal(*calls)
	}
	for p, want := range map[string]string{
		"companions/a/persona.md":        "persona",
		"code.db":                    "sqlite-code",
		"code.db-wal":                "wal-data",
		"code.db-shm":                "shm-data",
		"custom_acp_engines.json":    `[{"id":"my-acp"}]`,
		"builtin_acp_overrides.json": `[{"id":"codex","args":["--yolo"]}]`,
		"prompts/review.md":          "review",
		"attachments/img.png":        "pngbytes",
		"worktrees/proj1/wt.txt":     "wt",
		"verify-logs/run1.log":       "ok",
	} {
		b, e := os.ReadFile(filepath.Join(target, filepath.FromSlash(p)))
		if e != nil || string(b) != want {
			t.Fatalf("%s: got %q (%v), want %q", p, b, e, want)
		}
	}
	if _, e := os.Stat(filepath.Join(target, "renderer.log")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	b, e := os.ReadFile(filepath.Join(m.BootstrapDir, "location.json"))
	if e != nil || !containsPath(b, target) {
		t.Fatalf("%s %v", b, e)
	}
}
func TestMigrateNestedNewTargetAndRollback(t *testing.T) {
	m, _, target, _ := setup(t)
	nestedRoot := filepath.Join(filepath.Dir(target), "new-parent")
	nestedTarget := filepath.Join(nestedRoot, "sub", "data")
	m.beforeVerify = func() error { return errors.New("injected verify failure") }
	if e := m.Migrate(context.Background(), nestedTarget); e == nil {
		t.Fatal("expected failure")
	}
	if _, e := os.Stat(nestedRoot); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("created parent was not rolled back: %v", e)
	}
}
func TestResetToDefault(t *testing.T) {
	m, _, _, calls := setup(t)
	if e := os.WriteFile(filepath.Join(m.BootstrapDir, "USER.md"), []byte("stale"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := m.ResetToDefault(context.Background()); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(*calls, []string{"close", "relaunch", "quit"}) {
		t.Fatal(*calls)
	}
	b, e := os.ReadFile(filepath.Join(m.BootstrapDir, "USER.md"))
	if e != nil || string(b) != "hello" {
		t.Fatalf("got %q (%v), want hello", b, e)
	}
	if _, e := os.Stat(filepath.Join(m.BootstrapDir, "location.json")); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("location.json should be removed, got %v", e)
	}
	// Resetting again when already at default fails cleanly.
	m2 := &Migrator{Config: Config{SourceDir: m.BootstrapDir, BootstrapDir: m.BootstrapDir, Close: m.Close, Relaunch: m.Relaunch, Quit: m.Quit}}
	if e := m2.ResetToDefault(context.Background()); e == nil {
		t.Fatal("expected error when already at default")
	}

	// Verify rollback restores stale files and location.json.
	m3, src3, _, _ := setup(t)
	if e := os.WriteFile(filepath.Join(m3.BootstrapDir, "USER.md"), []byte("stale"), 0600); e != nil {
		t.Fatal(e)
	}
	m3.beforeVerify = func() error { return errors.New("injected verify failure") }
	if e := m3.ResetToDefault(context.Background()); e == nil {
		t.Fatal("expected rollback failure")
	}
	b, e = os.ReadFile(filepath.Join(m3.BootstrapDir, "USER.md"))
	if e != nil || string(b) != "stale" {
		t.Fatalf("stale file not restored: %q (%v)", b, e)
	}
	loc, e := os.ReadFile(filepath.Join(m3.BootstrapDir, "location.json"))
	if e != nil || !containsPath(loc, src3) {
		t.Fatalf("location.json not restored: %s (%v)", loc, e)
	}
}
func TestStatus(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	boot, err := BootstrapDir()
	if err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(dir, "custom-data")
	if err := os.MkdirAll(custom, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(custom, "code.db"), []byte("123456"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(custom, "renderer.log"), []byte("ignored"), 0600); err != nil {
		t.Fatal(err)
	}
	Configure(Config{SourceDir: custom, BootstrapDir: boot})
	t.Cleanup(func() { Configure(Config{}) })

	info, err := Status()
	if err != nil {
		t.Fatal(err)
	}
	if info.CurrentDir != custom || info.DefaultDir != boot || !info.IsCustom || info.TotalBytes != 6 {
		t.Fatalf("unexpected status: %+v", info)
	}
}
func containsPath(b []byte, p string) bool {
	var l Location
	return json.Unmarshal(b, &l) == nil && l.DataDir == p
}
func TestRejectPaths(t *testing.T) {
	m, src, target, calls := setup(t)
	if e := os.Mkdir(target, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(target, "x"), nil, 0600); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"", "relative", src, filepath.Join(src, "nested"), filepath.Dir(src), target} {
		if e := m.Migrate(context.Background(), p); e == nil {
			t.Errorf("accepted %q", p)
		}
	}
	if len(*calls) != 0 {
		t.Fatal(*calls)
	}
}
func TestRollback(t *testing.T) {
	for _, kind := range []string{"copy", "location", "sha", "relaunch"} {
		t.Run(kind, func(t *testing.T) {
			m, _, target, calls := setup(t)
			old, _ := os.ReadFile(filepath.Join(m.BootstrapDir, "location.json"))
			switch kind {
			case "copy":
				m.beforeCopy = func(name string) error {
					if name == "companions" {
						return errors.New("injected copy failure")
					}
					return nil
				}
			case "location":
				m.writeLocation = func(string, string) error { return errors.New("injected location failure") }
			case "sha":
				m.beforeVerify = func() error { return os.WriteFile(filepath.Join(target, "USER.md"), []byte("bad"), 0600) }
			case "relaunch":
				m.Relaunch = func() error {
					*calls = append(*calls, "relaunch")
					if len(*calls) == 2 {
						return errors.New("injected launch failure")
					}
					return nil
				}
			}
			if e := m.Migrate(context.Background(), target); e == nil {
				t.Fatal("expected failure")
			}
			if _, e := os.Stat(target); !errors.Is(e, os.ErrNotExist) {
				t.Fatalf("target remains: %v", e)
			}
			now, e := os.ReadFile(filepath.Join(m.BootstrapDir, "location.json"))
			if e != nil || string(old) != string(now) {
				t.Fatalf("location changed %q %v", now, e)
			}
			if (*calls)[0] != "close" || (*calls)[len(*calls)-1] != "quit" {
				t.Fatal(*calls)
			}
		})
	}
}
func TestSymlinkTarget(t *testing.T) {
	m, _, target, calls := setup(t)
	other := filepath.Join(filepath.Dir(target), "other")
	if e := os.Mkdir(other, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(other, target); e != nil {
		t.Skipf("symlink unavailable: %v", e)
	}
	if e := m.Migrate(context.Background(), target); e == nil {
		t.Fatal("accepted symlink")
	}
	if len(*calls) != 0 {
		t.Fatal(*calls)
	}
}
func TestSaveCompanionRoundTrip(t *testing.T) {
	root := t.TempDir()
	spec := tangma.CompanionSpec{Slug: "hello", Name: "糖包", ProviderID: "p", Model: "model", PermissionMode: indexdb.AcceptEdits, WorkspaceRoots: []string{"workspace", "a,b"}, Persona: "你好\n"}
	for i := 0; i < 2; i++ {
		if e := tangma.SaveCompanionSpec(root, spec); e != nil {
			t.Fatal(e)
		}
		b, e := os.ReadFile(filepath.Join(root, spec.Slug, "persona.md"))
		if e != nil {
			t.Fatal(e)
		}
		got, e := tangma.LoadCompanionSpec(spec.Slug, string(b))
		if e != nil || !reflect.DeepEqual(got, spec) {
			t.Fatalf("%+v %v", got, e)
		}
		spec.Name = "修改"
	}
	spec.Slug = "../bad"
	if tangma.SaveCompanionSpec(root, spec) == nil {
		t.Fatal("accepted bad slug")
	}
	if tangma.SaveCompanionSpec("", spec) == nil {
		t.Fatal("accepted empty root")
	}
}

func TestLegacyChineseDirAutoMigration(t *testing.T) {
	// 1. Rename success case
	t.Run("rename success", func(t *testing.T) {
		cfg := t.TempDir()
		t.Setenv("APPDATA", cfg)
		t.Setenv("XDG_CONFIG_HOME", cfg)

		legacyDir := filepath.Join(cfg, LegacyDataDirName)
		if err := os.MkdirAll(legacyDir, 0700); err != nil {
			t.Fatal(err)
		}
		dummyFile := filepath.Join(legacyDir, "state.json")
		if err := os.WriteFile(dummyFile, []byte(`{"theme":"dark"}`), 0600); err != nil {
			t.Fatal(err)
		}

		boot, err := BootstrapDir()
		if err != nil {
			t.Fatal(err)
		}
		expectedTarget := filepath.Join(cfg, DefaultDataDirName)
		if boot != expectedTarget {
			t.Fatalf("expected boot dir %q, got %q", expectedTarget, boot)
		}

		// Legacy dir should have been renamed to target
		if _, err := os.Stat(legacyDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected legacy dir to be removed, got err: %v", err)
		}
		targetFile := filepath.Join(boot, "state.json")
		data, err := os.ReadFile(targetFile)
		if err != nil || string(data) != `{"theme":"dark"}` {
			t.Fatalf("expected migrated state.json, got %s, err: %v", string(data), err)
		}

		resolved, err := ResolveDataDir()
		if err != nil || resolved != expectedTarget {
			t.Fatalf("expected resolved dir %q, got %q, err: %v", expectedTarget, resolved, err)
		}
	})

	// 2. Fallback behavior (rename failure falls back to location.json redirect)
	t.Run("rename fallback redirect", func(t *testing.T) {
		cfg := t.TempDir()
		t.Setenv("APPDATA", cfg)
		t.Setenv("XDG_CONFIG_HOME", cfg)

		legacyDir := filepath.Join(cfg, LegacyDataDirName)
		if err := os.MkdirAll(legacyDir, 0700); err != nil {
			t.Fatal(err)
		}
		dummyFile := filepath.Join(legacyDir, "state.json")
		if err := os.WriteFile(dummyFile, []byte(`{"theme":"light"}`), 0600); err != nil {
			t.Fatal(err)
		}

		origRename := osRename
		osRename = func(oldpath, newpath string) error {
			return errors.New("simulated access denied or cross-device link")
		}
		defer func() { osRename = origRename }()

		boot, err := BootstrapDir()
		if err != nil {
			t.Fatal(err)
		}
		expectedTarget := filepath.Join(cfg, DefaultDataDirName)
		if boot != expectedTarget {
			t.Fatalf("expected boot dir %q, got %q", expectedTarget, boot)
		}

		// Target dir should exist with location.json pointing to legacyDir
		loc, err := ReadLocation()
		if err != nil {
			t.Fatal(err)
		}
		if loc.DataDir != legacyDir {
			t.Fatalf("expected location.json DataDir %q, got %q", legacyDir, loc.DataDir)
		}

		// ResolveDataDir must resolve to legacyDir losslessly
		resolved, err := ResolveDataDir()
		if err != nil || resolved != legacyDir {
			t.Fatalf("expected resolved legacy dir %q, got %q, err: %v", legacyDir, resolved, err)
		}
		data, err := os.ReadFile(filepath.Join(resolved, "state.json"))
		if err != nil || string(data) != `{"theme":"light"}` {
			t.Fatalf("expected state.json in legacy dir, got %s, err: %v", string(data), err)
		}
	})
}

func TestReadLocationCorruptJSONReturnsError(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)

	boot, err := BootstrapDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(boot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(boot, "location.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadLocation(); err == nil {
		t.Fatal("expected ReadLocation error on corrupt location.json")
	}
	if _, err := ResolveDataDir(); err == nil {
		t.Fatal("expected ResolveDataDir error on corrupt location.json")
	}
}

func TestResetToDefaultPreservesBackupOnRestoreFailure(t *testing.T) {
	m, _, _, _ := setup(t)
	if err := os.WriteFile(filepath.Join(m.BootstrapDir, "USER.md"), []byte("stale-important-backup"), 0600); err != nil {
		t.Fatal(err)
	}
	m.beforeVerify = func() error { return errors.New("injected verify failure") }

	origRename := osRename
	osRename = func(oldpath, newpath string) error {
		if strings.Contains(filepath.Base(filepath.Dir(oldpath)), ".reset-backup-") {
			return errors.New("simulated restore rename failure")
		}
		return origRename(oldpath, newpath)
	}
	defer func() { osRename = origRename }()

	err := m.ResetToDefault(context.Background())
	if err == nil {
		t.Fatal("expected ResetToDefault failure")
	}
	if !strings.Contains(err.Error(), "backup preserved at") {
		t.Fatalf("expected preserved backup notice in error, got: %v", err)
	}

	entries, readErr := os.ReadDir(m.BootstrapDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var backupDir string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".reset-backup-") {
			backupDir = filepath.Join(m.BootstrapDir, entry.Name())
			break
		}
	}
	if backupDir == "" {
		t.Fatal("expected .reset-backup-* directory to be preserved on restore failure")
	}
	data, readErr := os.ReadFile(filepath.Join(backupDir, "USER.md"))
	if readErr != nil || string(data) != "stale-important-backup" {
		t.Fatalf("expected backup USER.md preserved, got %q, err=%v", string(data), readErr)
	}
}

func TestBootstrapDirSurfacesLegacyMigrationFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker-file")
	if err := os.WriteFile(blocker, []byte("not-a-dir"), 0600); err != nil {
		t.Fatal(err)
	}
	legacyDir := filepath.Join(dir, LegacyDataDirName)
	if err := os.MkdirAll(legacyDir, 0700); err != nil {
		t.Fatal(err)
	}
	origRename := osRename
	osRename = func(string, string) error { return errors.New("simulated rename failure") }
	defer func() { osRename = origRename }()

	if err := migrateLegacyDir(legacyDir, filepath.Join(blocker, DefaultDataDirName)); err == nil {
		t.Fatal("expected migrateLegacyDir to fail when fallback target cannot be created")
	}

	// Verify BootstrapDir does not swallow migrateLegacy errors.
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	origMigrate := migrateLegacy
	migrateLegacy = func(string, string) error { return errors.New("simulated migration failure") }
	defer func() { migrateLegacy = origMigrate }()
	if _, err := BootstrapDir(); err == nil {
		t.Fatal("expected BootstrapDir to surface legacy migration error")
	}
}
