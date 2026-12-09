package nativeui

import (
	"container/list"
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"

	"tangbao/adapters/nativeui/cds"
)

const (
	maxBotImageBytes        = 12 << 20
	maxBotImageCacheEntries = 48
)

type botCachedImage struct {
	src       ui.ImageSource
	localPath string
	rawBytes  []byte
	err       error
}

type botImageCacheEntry struct {
	key string
	val botCachedImage
}

type botImageCache struct {
	mu      sync.Mutex
	cap     int
	order   *list.List
	entries map[string]*list.Element
}

func newBotImageCache(capacity int) *botImageCache {
	if capacity <= 0 {
		capacity = maxBotImageCacheEntries
	}
	return &botImageCache{
		cap:     capacity,
		order:   list.New(),
		entries: make(map[string]*list.Element, capacity),
	}
}

func (c *botImageCache) get(key string) (botCachedImage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*botImageCacheEntry).val, true
	}
	return botCachedImage{}, false
}

func (c *botImageCache) put(key string, val botCachedImage) botCachedImage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		el.Value.(*botImageCacheEntry).val = val
		c.order.MoveToFront(el)
		return val
	}
	el := c.order.PushFront(&botImageCacheEntry{key: key, val: val})
	c.entries[key] = el
	for c.order.Len() > c.cap {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*botImageCacheEntry).key)
	}
	return val
}

func decodeBotImageBytes(data []byte, nameHint string) (ui.ImageSource, error) {
	if len(data) == 0 {
		return nil, errors.New("empty image")
	}
	if len(data) > maxBotImageBytes {
		return nil, errors.New("image too large")
	}
	trimmed := strings.TrimSpace(string(data[:min(len(data), 512)]))
	if strings.EqualFold(filepath.Ext(nameHint), ".svg") || strings.Contains(strings.ToLower(trimmed), "<svg") {
		svg, err := ui.ParseSVG(data)
		if err == nil && svg != nil {
			return svg, nil
		}
	}
	bmp, err := ui.DecodeBitmap(data)
	if err != nil {
		return nil, err
	}
	return bmp, nil
}

func decodeBotDataImage(rawURL string) (ui.ImageSource, []byte, error) {
	rest := strings.TrimPrefix(rawURL, "data:")
	meta, payload, ok := strings.Cut(rest, ",")
	if !ok {
		return nil, nil, errors.New("invalid data URI")
	}
	metaLow := strings.ToLower(meta)
	if !strings.HasPrefix(metaLow, "image/") {
		return nil, nil, errors.New("unsupported data URI media type")
	}
	var data []byte
	var err error
	if strings.Contains(metaLow, ";base64") {
		data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(payload))
		if err != nil {
			data, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(payload))
		}
	} else {
		var unescaped string
		unescaped, err = url.PathUnescape(payload)
		data = []byte(unescaped)
	}
	if err != nil {
		return nil, nil, err
	}
	hint := ""
	if strings.Contains(metaLow, "svg") {
		hint = ".svg"
	}
	src, err := decodeBotImageBytes(data, hint)
	return src, data, err
}

func (a *App) resolveBotLocalImagePath(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		if u, err := url.Parse(trimmed); err == nil {
			p := filepath.FromSlash(u.Path)
			// Windows file:///C:/... leaves a leading slash before drive letter.
			if len(p) >= 3 && (p[0] == '\\' || p[0] == '/') && p[2] == ':' {
				p = p[1:]
			}
			trimmed = p
		} else {
			trimmed = strings.TrimPrefix(trimmed, "file://")
		}
	}
	cand := filepath.FromSlash(trimmed)
	if filepath.IsAbs(cand) {
		return filepath.Clean(cand)
	}
	var roots []string
	if cwd := a.resolveTerminalCwd(); cwd != "" {
		roots = append(roots, cwd)
	}
	if a.deps.Dir != "" {
		roots = append(roots, a.deps.Dir, filepath.Join(a.deps.Dir, "media"))
	}
	for _, root := range roots {
		joined := filepath.Join(root, cand)
		if info, err := os.Stat(joined); err == nil && info.Mode().IsRegular() {
			return joined
		}
	}
	return cand
}

func (a *App) ensureBotImageCache() *botImageCache {
	if a.bot.imageCache == nil {
		a.bot.imageCache = newBotImageCache(maxBotImageCacheEntries)
	}
	return a.bot.imageCache
}

func (a *App) resolveBotMarkdownImage(rawURL string) botCachedImage {
	key := strings.TrimSpace(rawURL)
	if key == "" {
		return botCachedImage{err: errors.New("empty image URL")}
	}
	cache := a.ensureBotImageCache()
	if cached, ok := cache.get(key); ok {
		return cached
	}
	var res botCachedImage
	switch {
	case strings.HasPrefix(strings.ToLower(key), "data:"):
		src, rawBytes, err := decodeBotDataImage(key)
		res = botCachedImage{src: src, rawBytes: rawBytes, err: err}
	case strings.HasPrefix(strings.ToLower(key), "http://") || strings.HasPrefix(strings.ToLower(key), "https://"):
		if a.deps.DownloadBytes == nil {
			res = botCachedImage{err: errors.New("image download unavailable")}
			break
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		data, err := a.deps.DownloadBytes(ctx, key)
		cancel()
		if err != nil {
			res = botCachedImage{err: err}
			break
		}
		src, decErr := decodeBotImageBytes(data, key)
		res = botCachedImage{src: src, rawBytes: data, err: decErr}
	default:
		localPath := a.resolveBotLocalImagePath(key)
		info, err := os.Stat(localPath)
		if err != nil || !info.Mode().IsRegular() {
			res = botCachedImage{err: os.ErrNotExist}
			break
		}
		if info.Size() > maxBotImageBytes {
			res = botCachedImage{err: errors.New("image exceeds 12MB limit")}
			break
		}
		data, err := os.ReadFile(localPath)
		if err != nil {
			res = botCachedImage{err: err}
			break
		}
		src, decErr := decodeBotImageBytes(data, localPath)
		res = botCachedImage{src: src, localPath: localPath, rawBytes: data, err: decErr}
	}
	if res.err == nil && res.src != nil {
		return cache.put(key, res)
	}
	return res
}

func (a *App) loadBotMarkdownImage(rawURL string) (ui.ImageSource, error) {
	res := a.resolveBotMarkdownImage(rawURL)
	if res.err != nil {
		return nil, res.err
	}
	return res.src, nil
}

func (a *App) openBotImageLightbox(rawURL, alt string) {
	key := strings.TrimSpace(rawURL)
	if key == "" {
		return
	}
	cached, ok := a.ensureBotImageCache().get(key)
	if !ok || cached.src == nil {
		cached = a.resolveBotMarkdownImage(key)
	}
	if cached.src == nil {
		return
	}
	a.bot.lightboxSrc = cached.src
	a.bot.lightboxPath = cached.localPath
	a.bot.lightboxURL = key
	a.bot.lightboxAlt = alt
	a.bot.lightboxRaw = cached.rawBytes
	a.bot.lightboxOpen = true
}

func (a *App) saveBotImageBytes(defaultName string, raw []byte) {
	if len(raw) == 0 || a.deps.PickSavePath == nil {
		return
	}
	target, err := a.deps.PickSavePath(defaultName)
	if err != nil || strings.TrimSpace(target) == "" {
		return
	}
	if writeErr := writeFileAtomic0600(target, raw); writeErr != nil {
		a.Notify("保存图片失败：" + writeErr.Error())
		return
	}
	a.Notify("已保存图片：" + filepath.Base(target))
}

func (a *App) renderBotImageBlock(c *ui.Context, d *parser.Document, i int) bool {
	inlines := d.Inlines(i)
	type mdImgItem struct {
		dest  string
		alt   string
		title string
	}
	var items []mdImgItem
	for k := 0; k < len(inlines); {
		in := &inlines[k]
		next := in.Next
		if next <= k {
			next = k + 1
		}
		switch in.Kind {
		case parser.Image:
			if in.Pending || strings.TrimSpace(in.Dest) == "" {
				return false
			}
			alt := strings.TrimSpace(parser.PlainText(inlines[k+1 : next]))
			items = append(items, mdImgItem{dest: in.Dest, alt: alt, title: in.Title})
		case parser.SoftBreak, parser.LineBreak:
		case parser.Text:
			if strings.TrimSpace(in.Text) != "" {
				return false
			}
		default:
			return false
		}
		k = next
	}
	if len(items) == 0 {
		return false
	}

	pal := a.bot.mdPal
	cache := a.ensureBotImageCache()
	ui.Row(c).FillWidth().Wrap().Gap(cds.Space2).Children(func() {
		for idx, it := range items {
			item := it
			c.Key(item.dest + "#" + string(rune('0'+idx)))
			cached, ok := cache.get(item.dest)
			if !ok {
				// Trigger async preload without blocking UI; non-blocking local files decode quickly on UI if small,
				// or let markdown.Options.LoadImage load asynchronously via cache.
				if !strings.HasPrefix(strings.ToLower(item.dest), "http://") && !strings.HasPrefix(strings.ToLower(item.dest), "https://") {
					cached = a.resolveBotMarkdownImage(item.dest)
					ok = cached.src != nil
				} else {
					if a.bot.loadingImages == nil {
						a.bot.loadingImages = make(map[string]bool)
					}
					if !a.bot.loadingImages[item.dest] {
						a.bot.loadingImages[item.dest] = true
						urlCopy := item.dest
						go func() {
							_ = a.resolveBotMarkdownImage(urlCopy)
							a.postBotUI(func() {
								delete(a.bot.loadingImages, urlCopy)
								a.bot.mdServices.Invalidate()
							})
						}()
					}
				}
			}
			if !ok || cached.src == nil {
				lbl := item.alt
				if lbl == "" {
					lbl = "正在加载图片…"
				}
				ui.Row(c).
					Padding(cds.Space2, cds.Space3).
					Radius(cds.RadiusPanel).
					Background(pal.Surface0).
					Border(1, pal.Border).
					AlignItems(ui.Center).
					Gap(6).
					Children(func() {
						cds.IconView(c, "eye", cds.IconSizeSM, pal.TextMuted)
						ui.Text(c, lbl).FontSize(cds.TextCaption).TextColor(pal.TextMuted).SingleLine()
					})
				continue
			}

			var iw, ih float32
			switch s := cached.src.(type) {
			case *ui.Bitmap:
				bw, bh := s.Size()
				iw, ih = float32(bw), float32(bh)
			case *ui.SVG:
				iw, ih = s.Size()
			}
			card := ui.ButtonBase(c).
				MaxWidthPercent(100).
				Radius(cds.RadiusPanel).
				Background(pal.Surface1).
				Border(1, pal.Border).
				Clip().
				Label("预览图片 " + item.alt)
			if item.title != "" {
				card.Tooltip(item.title)
			} else if item.alt != "" {
				card.Tooltip(item.alt + "（点击放大预览）")
			} else {
				card.Tooltip("点击放大预览")
			}
			if card.Hovered() {
				card.Border(1, pal.BorderStrong).Shadow(0, 2, 10, 0, pal.ShadowSM)
			}
			cds.InteractiveCursor(card)
			card.Children(func() {
				imgEl := ui.Image(c, cached.src).
					MaxWidthPercent(100).
					MaxHeight(340).
					Fit(ui.Contain).
					Radius(cds.RadiusPanel - 1)
				if iw > 0 && ih > 0 {
					imgEl.AspectRatio(iw / ih)
				}
			})
			if card.Clicked() {
				a.openBotImageLightbox(item.dest, item.alt)
			}
			card.ContextMenu(func(m *ui.Menu) {
				if m.Item("放大预览").Chosen() {
					a.openBotImageLightbox(item.dest, item.alt)
				}
				if cached.localPath != "" {
					if m.Item("复制图片").Chosen() {
						_ = cds.CopyImageFileToClipboard(cached.localPath)
					}
					if a.deps.ShowInFolder != nil && m.Item("在资源管理器中显示").Chosen() {
						_ = a.deps.ShowInFolder(cached.localPath)
					}
				}
				if len(cached.rawBytes) > 0 && a.deps.PickSavePath != nil {
					if m.Item("另存为…").Chosen() {
						name := filepath.Base(item.dest)
						if name == "" || name == "." || name == "/" || strings.HasPrefix(name, "data:") {
							name = "image.png"
						}
						a.saveBotImageBytes(name, cached.rawBytes)
					}
				}
				if m.Item("复制图片地址").Chosen() {
					c.WriteClipboard(item.dest)
					a.Notify("已复制图片地址")
				}
			})
		}
	})
	return true
}

func (a *App) renderBotImageLightbox(c *ui.Context, pal cds.Palette) {
	if !a.bot.lightboxOpen || a.bot.lightboxSrc == nil {
		return
	}
	cds.ImageSourceLightboxWithPath(c, pal, &a.bot.lightboxOpen, a.bot.lightboxSrc, a.bot.lightboxPath)
	if !a.bot.lightboxOpen {
		a.bot.lightboxSrc = nil
		a.bot.lightboxPath = ""
		a.bot.lightboxURL = ""
		a.bot.lightboxAlt = ""
		a.bot.lightboxRaw = nil
	}
}
