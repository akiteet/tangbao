package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo"

	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/platform"
	"tangbao/internal/storage"
	"tangbao/internal/tangma"
)

type coreServices struct {
	dir       string
	secrets   *SecretsService
	index     *indexdb.DB
	memories  *memory.Engine
	state     *StateService
	theme     *ThemeService
	providers *ProviderService
}

func openCoreServices(applyTheme func(mygo.ThemeSource)) (*coreServices, error) {
	boot, err := storage.BootstrapDir()
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(boot, 0700); err != nil {
		return nil, err
	}
	dir, err := storage.ResolveDataDir()
	if err != nil {
		return nil, err
	}
	secrets := &SecretsService{dir: dir}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := migrateLegacyCompanionsDir(dir); err != nil {
		return nil, fmt.Errorf("迁移历史伙伴目录: %w", err)
	}
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		return nil, fmt.Errorf("初始化内置糖包: %w", err)
	}
	index, err := indexdb.Open(context.Background(), filepath.Join(dir, "index.db"))
	if err != nil {
		return nil, err
	}
	memories, err := memory.Open(dir, index, memory.Options{})
	if err != nil {
		_ = index.Close()
		return nil, err
	}
	state := &StateService{dir: dir, index: index}
	initialState, err := state.Load()
	if err != nil {
		log.Printf("theme: could not load state: %v", err)
	}
	applyTheme(persistedTheme(initialState))
	theme := &ThemeService{state: state, apply: applyTheme}
	// Provider metadata lives in indexdb. Keys stay in secrets.bin.
	providers := NewProviderService(state, secrets)
	return &coreServices{
		dir: dir, secrets: secrets, index: index, memories: memories,
		state: state, theme: theme, providers: providers,
	}, nil
}

func (c *coreServices) Close() error {
	return errors.Join(c.memories.Close(), c.index.Close())
}

// migrateLegacyCompanionsDir performs a one-time boundary migration renaming
// <dir>/baozis to <dir>/companions when the legacy directory exists and the
// target directory does not.
func migrateLegacyCompanionsDir(dir string) error {
	legacy := filepath.Join(dir, "baozis")
	target := filepath.Join(dir, "companions")
	if _, err := os.Stat(legacy); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if _, err := os.Stat(target); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(legacy, target)
}

// shutdown is the assembly seam; Service.Close owns idempotence and the budget.
func shutdown(closeEngine func() error) error { return closeEngine() }

var updateOverrideConfigured bool

// configureUpdater opts in to a local update directory (TANGBAO_UPDATE_DIR)
// or remote HTTPS feed URL (TANGBAO_UPDATE_URL). It only calls
// mygo.Updater.SetSource and never performs network requests on boot.
func configureUpdater() {
	if dir := strings.TrimSpace(os.Getenv("TANGBAO_UPDATE_DIR")); dir != "" {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			log.Printf("updater: TANGBAO_UPDATE_DIR %q is not a directory", dir)
			return
		}
		mygo.Updater.SetSource(staticUpdateDir(dir))
		updateOverrideConfigured = true
		return
	}
	if rawURL := strings.TrimSpace(os.Getenv("TANGBAO_UPDATE_URL")); rawURL != "" {
		src, err := newRemoteUpdateURL(rawURL)
		if err != nil {
			log.Printf("updater: invalid TANGBAO_UPDATE_URL %q: %v", rawURL, err)
			return
		}
		mygo.Updater.SetSource(src)
		updateOverrideConfigured = true
	}
}

type remoteUpdateURL struct {
	base string
}

func newRemoteUpdateURL(raw string) (remoteUpdateURL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return remoteUpdateURL{}, errors.New("invalid URL")
	}
	if !platform.IsAllowedUpdateURL(u) {
		return remoteUpdateURL{}, errors.New("updates require HTTPS (or loopback HTTP)")
	}
	return remoteUpdateURL{base: strings.TrimRight(u.String(), "/")}, nil
}

func (r remoteUpdateURL) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	manifestURL := r.base
	if !strings.HasSuffix(strings.ToLower(manifestURL), ".json") {
		manifestURL += "/update-" + runtime.GOOS + "-" + runtime.GOARCH + ".json"
	}
	return platform.OpenUpdateStream(ctx, manifestURL)
}

func (r remoteUpdateURL) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("empty update URL")
	}
	if u, err := url.Parse(rawURL); err == nil && u.IsAbs() {
		return platform.OpenUpdateStream(ctx, rawURL)
	}
	baseParsed, err := url.Parse(r.base)
	if err != nil {
		return nil, err
	}
	relParsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	return platform.OpenUpdateStream(ctx, baseParsed.ResolveReference(relParsed).String())
}

// staticUpdateDir serves the files mygo build writes (update-<os>-<arch>.json
// and the relative names in that manifest) from one directory.
type staticUpdateDir string

func (s staticUpdateDir) Manifest(context.Context, bool) (io.ReadCloser, error) {
	return openStaticUpdate(string(s), "update-"+runtime.GOOS+"-"+runtime.GOARCH+".json")
}

func (s staticUpdateDir) Open(_ context.Context, rawURL string) (io.ReadCloser, error) {
	return openStaticUpdate(string(s), rawURL)
}

func openStaticUpdate(dir, raw string) (io.ReadCloser, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("empty update path")
	}
	if u, err := url.Parse(raw); err == nil && u.IsAbs() {
		return nil, fmt.Errorf("refusing to download %s: updates need HTTPS (file:// is not a static directory check)", raw)
	}
	if filepath.IsAbs(raw) {
		return nil, fmt.Errorf("refusing absolute update path %s", raw)
	}
	rel := filepath.Clean(raw)
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("refusing update path %s outside the static directory", raw)
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	full, err := filepath.Abs(filepath.Join(root, rel))
	if err != nil {
		return nil, err
	}
	relToRoot, err := filepath.Rel(root, full)
	if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("refusing update path %s outside the static directory", raw)
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("update file %s is not a regular file", raw)
	}
	return f, nil
}
