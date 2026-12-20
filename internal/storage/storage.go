package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

type Location struct {
	DataDir string `json:"data_dir"`
}

const (
	DefaultDataDirName = "Tangbao"
	LegacyDataDirName  = "糖包"
)

var osRename = os.Rename
var migrateLegacy = migrateLegacyDir

// migrateLegacyDir performs a silent one-time migration from legacyDir ("糖包") to targetDir ("Tangbao").
// If targetDir does not exist and legacyDir exists:
//  1. Attempts osRename(legacyDir, targetDir).
//  2. If rename fails (e.g. locked or cross-device), creates targetDir and writes location.json
//     pointing to legacyDir so existing data is preserved 100% losslessly.
func migrateLegacyDir(legacyDir, targetDir string) error {
	if _, err := os.Stat(targetDir); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	info, err := os.Stat(legacyDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}

	// Try atomic rename first
	renameErr := osRename(legacyDir, targetDir)
	if renameErr == nil {
		return nil
	}

	// Rename failed (e.g. cross-device or locked). Fallback: create target and redirect via location.json
	if err := os.MkdirAll(targetDir, 0700); err != nil {
		return fmt.Errorf("rename %q to %q (%v); create target dir: %w", legacyDir, targetDir, renameErr, err)
	}
	if err := writeLocationAt(targetDir, legacyDir); err != nil {
		return fmt.Errorf("rename %q to %q (%v); write location redirect: %w", legacyDir, targetDir, renameErr, err)
	}
	return nil
}

func BootstrapDir() (string, error) {
	d, e := os.UserConfigDir()
	if e != nil {
		return "", e
	}
	target := filepath.Join(d, DefaultDataDirName)
	legacy := filepath.Join(d, LegacyDataDirName)
	if err := migrateLegacy(legacy, target); err != nil {
		log.Printf("storage: legacy directory migration failed: %v", err)
		return "", fmt.Errorf("migrate legacy data directory: %w", err)
	}
	return target, nil
}
func ReadLocation() (Location, error) {
	d, e := BootstrapDir()
	if e != nil {
		return Location{}, e
	}
	locationPath := filepath.Join(d, "location.json")
	b, e := os.ReadFile(locationPath)
	if errors.Is(e, os.ErrNotExist) {
		return Location{}, nil
	}
	if e != nil {
		return Location{}, e
	}
	var l Location
	if err := json.Unmarshal(b, &l); err != nil {
		return Location{}, fmt.Errorf("parse %s: %w", locationPath, err)
	}
	return l, nil
}
func writeLocationAt(boot, dir string) error {
	b, e := json.Marshal(Location{DataDir: dir})
	if e != nil {
		return e
	}
	if e = os.MkdirAll(boot, 0700); e != nil {
		return e
	}
	return atomicWrite(filepath.Join(boot, "location.json"), b)
}
func atomicWrite(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".location-*")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	e = errors.Join(e, f.Close())
	if e != nil {
		return e
	}
	return os.Rename(name, path)
}
func WriteLocation(dir string) error {
	if !validDir(dir) {
		return errors.New("data directory must be absolute")
	}
	d, e := BootstrapDir()
	if e != nil {
		return e
	}
	return writeLocationAt(d, filepath.Clean(dir))
}
func ResolveDataDir() (string, error) {
	d, e := BootstrapDir()
	if e != nil {
		return "", e
	}
	l, e := ReadLocation()
	if e != nil {
		return "", e
	}
	if validDir(l.DataDir) {
		info, statErr := os.Stat(l.DataDir)
		if errors.Is(statErr, os.ErrNotExist) || (statErr == nil && info.IsDir()) {
			return filepath.Clean(l.DataDir), nil
		}
	}
	return d, nil
}

func validDir(dir string) bool {
	if strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
		return false
	}
	if runtime.GOOS == "windows" {
		rest := strings.TrimLeft(strings.TrimPrefix(filepath.Clean(dir), filepath.VolumeName(dir)), `\/`)
		if rest != "" && !filepath.IsLocal(rest) {
			return false
		}
		if strings.ContainsAny(rest, `<>:"|?*`) {
			return false
		}
	}
	return true
}

type Config struct {
	SourceDir, BootstrapDir string
	Close                   func() error
	Relaunch                func() error
	Quit                    func()
}
type Migrator struct {
	Config
	beforeCopy    func(string) error
	beforeVerify  func() error
	writeLocation func(string, string) error
}

var configMu sync.Mutex
var current Config

func Configure(c Config) { configMu.Lock(); defer configMu.Unlock(); current = c }

// StorageInfo describes the current and default data storage locations.
type StorageInfo struct {
	CurrentDir string `json:"currentDir"`
	DefaultDir string `json:"defaultDir"`
	IsCustom   bool   `json:"isCustom"`
	TotalBytes int64  `json:"totalBytes"`
}

// Status returns the active data directory, default directory, whether a custom
// path is active, and the total byte size of managed storage entries.
func Status() (StorageInfo, error) {
	defaultDir, err := BootstrapDir()
	if err != nil {
		return StorageInfo{}, err
	}
	configMu.Lock()
	configuredSource := strings.TrimSpace(current.SourceDir)
	configMu.Unlock()

	currentDir := configuredSource
	if currentDir == "" {
		currentDir, err = ResolveDataDir()
		if err != nil {
			return StorageInfo{}, err
		}
	}
	currentDir = filepath.Clean(currentDir)
	defaultDir = filepath.Clean(defaultDir)
	return StorageInfo{
		CurrentDir: currentDir,
		DefaultDir: defaultDir,
		IsCustom:   !samePath(currentDir, defaultDir),
		TotalBytes: entriesTotalBytes(currentDir),
	}, nil
}

func MigrateDataDir(ctx context.Context, target string) error {
	configMu.Lock()
	defer configMu.Unlock()
	return (&Migrator{Config: current}).Migrate(ctx, target)
}

// ResetToDefault migrates data back to the default bootstrap directory and relaunches.
func ResetToDefault(ctx context.Context) error {
	configMu.Lock()
	defer configMu.Unlock()
	return (&Migrator{Config: current}).ResetToDefault(ctx)
}

var entries = []string{
	"USER.md",
	"AGENT.md",
	"state.json",
	"secrets.bin",
	"custom_acp_engines.json",
	"builtin_acp_overrides.json",
	"index.db",
	"index.db-wal",
	"index.db-shm",
	"code.db",
	"code.db-wal",
	"code.db-shm",
	"companions",
	"skills",
	"prompts",
	"agent-sessions",
	"sessions",
	"rooms",
	"attachments",
	"worktrees",
	"verify-logs",
}

func samePath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func entriesTotalBytes(dir string) int64 {
	var total int64
	for _, name := range entries {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			if info.Mode().IsRegular() {
				total += info.Size()
			}
			continue
		}
		_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
				total += fi.Size()
			}
			return nil
		})
	}
	return total
}

func noLinks(path string) error {
	path = filepath.Clean(path)
	for {
		info, e := os.Lstat(path)
		if e == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("包含符号链接或目录联接，无法安全迁移: %s", path)
		}
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		parent := filepath.Dir(path)
		if parent == path {
			break
		}
		path = parent
	}
	return nil
}

func nested(a, b string) bool {
	r, e := filepath.Rel(a, b)
	return e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

func validateSourceEntries(ctx context.Context, source string) error {
	for _, name := range entries {
		path := filepath.Join(source, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := filepath.WalkDir(path, func(path string, _ os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("包含符号链接或目录联接，无法安全迁移: %s", path)
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("包含非常规文件，无法安全迁移: %s", path)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func probeWritableDir(dir string) error {
	probe, err := os.CreateTemp(dir, ".tangbao-write-")
	if err != nil {
		return fmt.Errorf("目标路径不可写: %w", err)
	}
	pn := probe.Name()
	err = probe.Close()
	err = errors.Join(err, os.Remove(pn))
	if err != nil {
		return fmt.Errorf("目标路径不可写: %w", err)
	}
	return nil
}

func findExistingAncestor(path string) (existing string, firstMissing string, err error) {
	cur := filepath.Clean(path)
	var prev string
	for {
		info, statErr := os.Stat(cur)
		if statErr == nil {
			if !info.IsDir() {
				return "", "", errors.New("目标路径的上级目录不是文件夹")
			}
			return cur, prev, nil
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return "", "", statErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", errors.New("目标路径的上级目录不存在")
		}
		prev = cur
		cur = parent
	}
}

type fileCheck struct {
	src, dst string
	size     int64
	hash     [32]byte
}

func copyEntries(ctx context.Context, source, target string, beforeCopy func(string) error) ([]fileCheck, []string, error) {
	var checks []fileCheck
	var ownedPaths []string
	for _, name := range entries {
		src := filepath.Join(source, name)
		_, e := os.Lstat(src)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, ownedPaths, e
		}
		if beforeCopy != nil {
			if e = beforeCopy(name); e != nil {
				return nil, ownedPaths, e
			}
		}
		e = filepath.WalkDir(src, func(path string, _ os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if e := ctx.Err(); e != nil {
				return e
			}
			info, e := os.Lstat(path)
			if e != nil {
				return e
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("包含符号链接或目录联接，无法安全迁移: %s", path)
			}
			rel, e := filepath.Rel(source, path)
			if e != nil {
				return e
			}
			dst := filepath.Join(target, rel)
			if info.IsDir() {
				err := os.Mkdir(dst, 0700)
				if err == nil && path == src {
					ownedPaths = append(ownedPaths, dst)
				}
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("包含非常规文件，无法安全迁移: %s", path)
			}
			in, e := os.Open(path)
			if e != nil {
				return e
			}
			out, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e != nil {
				in.Close()
				return e
			}
			if path == src {
				ownedPaths = append(ownedPaths, dst)
			}
			hash := sha256.New()
			n, e := io.Copy(io.MultiWriter(out, hash), in)
			e = errors.Join(e, in.Close(), out.Close())
			if e != nil {
				return e
			}
			var sum [32]byte
			copy(sum[:], hash.Sum(nil))
			checks = append(checks, fileCheck{path, dst, n, sum})
			return nil
		})
		if e != nil {
			return nil, ownedPaths, e
		}
	}
	return checks, ownedPaths, nil
}

func verifyChecks(ctx context.Context, checks []fileCheck, beforeVerify func() error) error {
	if beforeVerify != nil {
		if e := beforeVerify(); e != nil {
			return e
		}
	}
	for _, item := range checks {
		if e := ctx.Err(); e != nil {
			return e
		}
		f, e := os.Open(item.dst)
		if e != nil {
			return e
		}
		h := sha256.New()
		n, e := io.Copy(h, f)
		e = errors.Join(e, f.Close())
		if e != nil {
			return e
		}
		if n != item.size || !equalHash(h.Sum(nil), item.hash[:]) {
			return fmt.Errorf("文件完整性校验失败: %s", item.src)
		}
		src, e := os.Open(item.src)
		if e != nil {
			return e
		}
		sh := sha256.New()
		sn, e := io.Copy(sh, src)
		e = errors.Join(e, src.Close())
		if e != nil {
			return e
		}
		if sn != item.size || !equalHash(sh.Sum(nil), item.hash[:]) {
			return fmt.Errorf("迁移过程中源文件发生变化: %s", item.src)
		}
	}
	return nil
}

func (m *Migrator) Migrate(ctx context.Context, target string) (result error) {
	c := m.Config
	if strings.TrimSpace(target) == "" || !filepath.IsAbs(target) || !filepath.IsAbs(c.SourceDir) || !filepath.IsAbs(c.BootstrapDir) {
		return errors.New("源目录、引导目录和目标目录必须为绝对路径")
	}
	source := filepath.Clean(c.SourceDir)
	boot := filepath.Clean(c.BootstrapDir)
	target = filepath.Clean(target)
	if !validDir(target) {
		return errors.New("目标路径格式无效")
	}
	if samePath(target, boot) {
		return m.ResetToDefault(ctx)
	}
	if nested(source, target) || nested(target, source) || nested(target, boot) {
		return errors.New("源目录、引导目录和目标目录不能重叠或互相包含")
	}
	if e := noLinks(source); e != nil {
		return e
	}
	if e := noLinks(target); e != nil {
		return e
	}
	if e := noLinks(boot); e != nil {
		return e
	}
	info, e := os.Stat(source)
	if e != nil {
		return fmt.Errorf("源目录不存在或无法访问: %w", e)
	}
	if !info.IsDir() {
		return errors.New("源目录不是有效文件夹")
	}
	created := false
	info, e = os.Lstat(target)
	if errors.Is(e, os.ErrNotExist) {
		created = true
	} else if e != nil {
		return e
	} else if !info.IsDir() {
		return errors.New("目标路径不是文件夹")
	} else {
		list, e := os.ReadDir(target)
		if e != nil {
			return e
		}
		if len(list) != 0 {
			return errors.New("目标文件夹不为空，请选择一个空文件夹")
		}
	}

	// Reject links and special files in the selected source tree before closing services.
	if err := validateSourceEntries(ctx, source); err != nil {
		return err
	}
	probeDir := target
	var createdRoot string
	if created {
		ancestor, firstMissing, err := findExistingAncestor(target)
		if err != nil {
			return err
		}
		probeDir = ancestor
		createdRoot = firstMissing
	}
	if e = probeWritableDir(probeDir); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if c.Close == nil || c.Relaunch == nil || c.Quit == nil {
		return errors.New("迁移服务未初始化，请重启应用后重试")
	}
	locationPath := filepath.Join(boot, "location.json")
	original, origErr := os.ReadFile(locationPath)
	if origErr != nil && !errors.Is(origErr, os.ErrNotExist) {
		return origErr
	}
	if e = noLinks(locationPath); e != nil {
		return e
	}
	committed := false
	var ownedPaths []string
	defer func() {
		if result == nil {
			return
		}
		if committed {
			if origErr == nil {
				result = errors.Join(result, atomicWrite(locationPath, original))
			} else if e := os.Remove(locationPath); e != nil && !errors.Is(e, os.ErrNotExist) {
				result = errors.Join(result, e)
			}
		}
		if createdRoot != "" {
			result = errors.Join(result, os.RemoveAll(createdRoot))
		} else {
			for _, path := range ownedPaths {
				result = errors.Join(result, os.RemoveAll(path))
			}
		}
		log.Printf("data migration failed: %v", result)
		if e := c.Relaunch(); e != nil {
			result = errors.Join(result, fmt.Errorf("restart old configuration: %w", e))
			log.Printf("data migration restart failed: %v", e)
		}
		c.Quit()
	}()
	if e = c.Close(); e != nil {
		return fmt.Errorf("关闭本地服务或数据库失败: %w", e)
	}
	if created {
		if e = os.MkdirAll(target, 0700); e != nil {
			return fmt.Errorf("创建目标文件夹失败: %w", e)
		}
	}
	checks, owned, e := copyEntries(ctx, source, target, m.beforeCopy)
	ownedPaths = owned
	if e != nil {
		return e
	}
	if e = verifyChecks(ctx, checks, m.beforeVerify); e != nil {
		return e
	}
	writeLocation := writeLocationAt
	if m.writeLocation != nil {
		writeLocation = m.writeLocation
	}
	if e = writeLocation(boot, target); e != nil {
		return e
	}
	committed = true
	if e = c.Relaunch(); e != nil {
		return fmt.Errorf("重启应用失败: %w", e)
	}
	c.Quit()
	return nil
}

// ResetToDefault migrates data from a custom directory back to BootstrapDir.
func (m *Migrator) ResetToDefault(ctx context.Context) (result error) {
	c := m.Config
	if !filepath.IsAbs(c.SourceDir) || !filepath.IsAbs(c.BootstrapDir) {
		return errors.New("源目录和引导目录必须为绝对路径")
	}
	source := filepath.Clean(c.SourceDir)
	boot := filepath.Clean(c.BootstrapDir)
	if samePath(source, boot) {
		return errors.New("当前已在使用默认存储位置")
	}
	if e := noLinks(source); e != nil {
		return e
	}
	if e := noLinks(boot); e != nil {
		return e
	}
	info, e := os.Stat(source)
	if e != nil {
		return fmt.Errorf("源目录不存在或无法访问: %w", e)
	}
	if !info.IsDir() {
		return errors.New("源目录不是有效文件夹")
	}
	if e = os.MkdirAll(boot, 0700); e != nil {
		return fmt.Errorf("创建默认目录失败: %w", e)
	}
	if e = probeWritableDir(boot); e != nil {
		return e
	}
	if e = validateSourceEntries(ctx, source); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if c.Close == nil || c.Relaunch == nil || c.Quit == nil {
		return errors.New("迁移服务未初始化，请重启应用后重试")
	}
	locationPath := filepath.Join(boot, "location.json")
	original, origErr := os.ReadFile(locationPath)
	if origErr != nil && !errors.Is(origErr, os.ErrNotExist) {
		return origErr
	}
	if e = noLinks(locationPath); e != nil {
		return e
	}
	committed := false
	var backupDir string
	var backedUp []string
	var ownedPaths []string
	defer func() {
		if result == nil {
			if backupDir != "" {
				_ = os.RemoveAll(backupDir)
			}
			return
		}
		if committed {
			if origErr == nil {
				result = errors.Join(result, atomicWrite(locationPath, original))
			}
		}
		for _, path := range ownedPaths {
			result = errors.Join(result, os.RemoveAll(path))
		}
		restoreFailed := false
		for _, name := range backedUp {
			if err := osRename(filepath.Join(backupDir, name), filepath.Join(boot, name)); err != nil {
				restoreFailed = true
				result = errors.Join(result, fmt.Errorf("restore backup %s: %w", name, err))
			}
		}
		if backupDir != "" {
			if restoreFailed {
				result = errors.Join(result, fmt.Errorf("backup preserved at %s", backupDir))
			} else if err := os.RemoveAll(backupDir); err != nil {
				result = errors.Join(result, fmt.Errorf("remove backup %s: %w", backupDir, err))
			}
		}
		log.Printf("reset to default storage failed: %v", result)
		if e := c.Relaunch(); e != nil {
			result = errors.Join(result, fmt.Errorf("restart old configuration: %w", e))
			log.Printf("reset to default restart failed: %v", e)
		}
		c.Quit()
	}()
	if e = c.Close(); e != nil {
		return fmt.Errorf("关闭本地服务或数据库失败: %w", e)
	}
	backupDir, e = os.MkdirTemp(boot, ".reset-backup-*")
	if e != nil {
		return fmt.Errorf("准备默认目录备份失败: %w", e)
	}
	for _, name := range entries {
		dst := filepath.Join(boot, name)
		if _, err := os.Lstat(dst); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := osRename(dst, filepath.Join(backupDir, name)); err != nil {
			return fmt.Errorf("备份默认目录旧文件失败: %w", err)
		}
		backedUp = append(backedUp, name)
	}
	checks, owned, e := copyEntries(ctx, source, boot, m.beforeCopy)
	ownedPaths = owned
	if e != nil {
		return e
	}
	if e = verifyChecks(ctx, checks, m.beforeVerify); e != nil {
		return e
	}
	if m.writeLocation != nil {
		if e = m.writeLocation(boot, ""); e != nil {
			return e
		}
	} else if e = os.Remove(locationPath); e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	committed = true
	if e = c.Relaunch(); e != nil {
		return fmt.Errorf("重启应用失败: %w", e)
	}
	c.Quit()
	return nil
}
func equalHash(a, b []byte) bool { return string(a) == string(b) }
