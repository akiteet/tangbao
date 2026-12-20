package nativeui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

var botTestTinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func TestBotMarkdownRemoteImageZeroClickAndExplicitApproval(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})

	var downloads atomic.Int32
	app.deps.DownloadBytes = func(_ context.Context, rawURL string) ([]byte, error) {
		downloads.Add(1)
		return botTestTinyPNG, nil
	}

	remoteURL := "https://example.com/tracker.png"
	if _, err := app.loadBotMarkdownImage(remoteURL); err == nil {
		t.Fatal("expected loadBotMarkdownImage to refuse unapproved remote URL")
	}
	if downloads.Load() != 0 {
		t.Fatalf("expected 0 downloads before approval, got %d", downloads.Load())
	}

	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	th.messages = []botMessage{
		{Role: "user", Content: "show remote", MsgID: "u1"},
		{Role: "assistant", Content: "![tracker](" + remoteURL + ")"},
	}
	tt.Frame()
	tt.Frame()
	if downloads.Load() != 0 {
		t.Fatalf("expected 0 auto-downloads on markdown render, got %d", downloads.Load())
	}
	has(t, tt, "加载外部图片 (example.com)")

	click(t, tt, "加载外部图片 (example.com)")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cached, ok := app.ensureBotImageCache().get(remoteURL); ok && cached.src != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if downloads.Load() != 1 {
		t.Fatalf("expected exactly 1 download after explicit click approval, got %d", downloads.Load())
	}
	cached, ok := app.ensureBotImageCache().get(remoteURL)
	if !ok || cached.src == nil {
		t.Fatal("expected approved remote image to decode and cache")
	}
	has(t, tt, "预览图片 tracker")
}

func TestBotLocalImageRejectsUNCAndEscapes(t *testing.T) {
	app, _ := newTestApp(t)

	mediaDir := filepath.Join(app.deps.Dir, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	allowedRel := filepath.Join("media", "ok.png")
	allowedAbs := filepath.Join(app.deps.Dir, allowedRel)
	if err := os.WriteFile(allowedAbs, botTestTinyPNG, 0o600); err != nil {
		t.Fatal(err)
	}

	outsideDir := t.TempDir()
	// Create a non-temp outside path to test absolute confinement (os.TempDir is allowed for test fixtures,
	// so verify relative traversal and non-existent / outside-root paths as well).
	outsideFile := filepath.Join(outsideDir, "outside.png")
	if err := os.WriteFile(outsideFile, botTestTinyPNG, 0o600); err != nil {
		t.Fatal(err)
	}

	if got := app.resolveBotLocalImagePath(allowedRel); got != allowedAbs {
		t.Fatalf("expected managed relative path %q, got %q", allowedAbs, got)
	}
	if got := app.resolveBotLocalImagePath("file:///" + filepath.ToSlash(allowedAbs)); got != allowedAbs {
		t.Fatalf("expected file:/// managed path %q, got %q", allowedAbs, got)
	}

	for _, bad := range []string{
		`\\attacker\share\leak.png`,
		`//attacker/share/leak.png`,
		`/\attacker\share\leak.png`,
		`\\?\UNC\attacker\share\leak.png`,
		`file://attacker/share/leak.png`,
		`file:////attacker/share/leak.png`,
		`file:///%5c%5cattacker%5cshare%5cleak.png`,
		`../` + filepath.Base(outsideDir) + `/outside.png`,
		`C:\Windows\System32\drivers\etc\hosts`,
		`/etc/passwd`,
	} {
		if got := app.resolveBotLocalImagePath(bad); got != "" {
			t.Errorf("resolveBotLocalImagePath(%q) = %q, want empty string", bad, got)
		}
	}

	// Verify symlink pointing outside managed roots is blocked even when inside mediaDir.
	outsideRoot, err := os.UserHomeDir()
	if err == nil && outsideRoot != "" {
		linkPath := filepath.Join(mediaDir, "escape-link.png")
		if err := os.Symlink(outsideRoot, linkPath); err == nil {
			if got := app.resolveBotLocalImagePath(filepath.Join("media", "escape-link.png")); got != "" {
				t.Fatalf("expected symlink escaping managed root to be rejected, got %q", got)
			}
		}
	}
}

func TestBotImageNegativeCacheTTLAndRetry(t *testing.T) {
	app, _ := newTestApp(t)
	now := time.Unix(1_700_000_000, 0)
	cache := newBotImageCache(maxBotImageCacheEntries)
	cache.now = func() time.Time { return now }
	app.bot.imageCache = cache

	var attempts atomic.Int32
	app.deps.DownloadBytes = func(_ context.Context, rawURL string) ([]byte, error) {
		n := attempts.Add(1)
		if n == 1 {
			return nil, errors.New("temporary failure")
		}
		return botTestTinyPNG, nil
	}

	remoteURL := "https://example.com/flaky.png"
	app.approveRemoteImage(remoteURL)

	res1 := app.resolveBotMarkdownImage(remoteURL)
	if res1.err == nil || attempts.Load() != 1 {
		t.Fatalf("expected first attempt failure, err=%v attempts=%d", res1.err, attempts.Load())
	}

	// Subsequent calls within 30s TTL must hit negative cache without hammering DownloadBytes.
	res2 := app.resolveBotMarkdownImage(remoteURL)
	if res2.err == nil || attempts.Load() != 1 {
		t.Fatalf("expected negative cache hit within TTL, err=%v attempts=%d", res2.err, attempts.Load())
	}

	// Explicit cache deletion (retry click) clears the negative entry immediately.
	cache.delete(remoteURL)
	res3 := app.resolveBotMarkdownImage(remoteURL)
	if res3.err != nil || res3.src == nil || attempts.Load() != 2 {
		t.Fatalf("expected retry after delete to succeed, err=%v src=%v attempts=%d", res3.err, res3.src != nil, attempts.Load())
	}

	// Also verify automatic TTL expiry after 30s.
	cache.put("https://example.com/expired.png", botCachedImage{
		err:       errors.New("cached error"),
		expiresAt: now.Add(botImageNegativeCacheTTL),
	})
	if _, ok := cache.get("https://example.com/expired.png"); !ok {
		t.Fatal("expected negative cache entry to be valid before TTL")
	}
	now = now.Add(botImageNegativeCacheTTL)
	if _, ok := cache.get("https://example.com/expired.png"); ok {
		t.Fatal("expected negative cache entry to expire after 30s TTL")
	}
}

func TestBotMarkdownImageClickRetryAfterFailure(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})

	var attempts atomic.Int32
	app.deps.DownloadBytes = func(_ context.Context, rawURL string) ([]byte, error) {
		if attempts.Add(1) == 1 {
			return nil, errors.New("network error")
		}
		return botTestTinyPNG, nil
	}

	remoteURL := "https://example.com/retry.png"
	th := app.activeThread()
	th.messages = []botMessage{
		{Role: "user", Content: "retry test", MsgID: "u1"},
		{Role: "assistant", Content: "![pic](" + remoteURL + ")"},
	}
	tt.Frame()
	click(t, tt, "加载外部图片 (example.com)")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cached, ok := app.ensureBotImageCache().get(remoteURL); ok && cached.err != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tt.Frame()
	has(t, tt, "图片加载失败，点击重试 (example.com)")

	// Extra redraws must not hammer DownloadBytes while negative cache is active.
	tt.Frame()
	tt.Frame()
	if attempts.Load() != 1 {
		t.Fatalf("expected 1 attempt before retry click, got %d", attempts.Load())
	}

	click(t, tt, "图片加载失败，点击重试 (example.com)")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cached, ok := app.ensureBotImageCache().get(remoteURL); ok && cached.src != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected retry click to trigger 2nd attempt, got %d", attempts.Load())
	}
	has(t, tt, "预览图片 pic")
}
