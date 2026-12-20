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
	maxBotImageBytes         = 12 << 20
	maxBotImageCacheEntries  = 48
	botImageNegativeCacheTTL = 30 * time.Second
)

type botCachedImage struct {
	src       ui.ImageSource
	localPath string
	rawBytes  []byte
	err       error
	expiresAt time.Time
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
	now     func() time.Time
}

func newBotImageCache(capacity int) *botImageCache {
	if capacity <= 0 {
		capacity = maxBotImageCacheEntries
	}
	return &botImageCache{
		cap:     capacity,
		order:   list.New(),
		entries: make(map[string]*list.Element, capacity),
		now:     time.Now,
	}
}

func (c *botImageCache) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *botImageCache) get(key string) (botCachedImage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		entry := el.Value.(*botImageCacheEntry)
		if !entry.val.expiresAt.IsZero() && !c.currentTime().Before(entry.val.expiresAt) {
			c.order.Remove(el)
			delete(c.entries, key)
			return botCachedImage{}, false
		}
		c.order.MoveToFront(el)
		return entry.val, true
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

func (c *botImageCache) delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		c.order.Remove(el)
		delete(c.entries, key)
	}
}

func isRemoteImageURL(rawURL string) bool {
	low := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
}

func remoteImageHost(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err == nil {
		if host := strings.TrimSpace(u.Hostname()); host != "" {
			return host
		}
	}
	return "未知来源"
}

func (a *App) isRemoteImageApproved(rawURL string) bool {
	key := strings.TrimSpace(rawURL)
	if key == "" {
		return false
	}
	a.bot.approvedImagesMu.RLock()
	defer a.bot.approvedImagesMu.RUnlock()
	return a.bot.approvedRemoteImages[key]
}

func (a *App) approveRemoteImage(rawURL string) {
	key := strings.TrimSpace(rawURL)
	if key == "" {
		return
	}
	a.bot.approvedImagesMu.Lock()
	if a.bot.approvedRemoteImages == nil {
		a.bot.approvedRemoteImages = make(map[string]bool)
	}
	a.bot.approvedRemoteImages[key] = true
	a.bot.approvedImagesMu.Unlock()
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

func isUNCOrDevicePath(p string) bool {
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) || strings.HasPrefix(p, `/\`) || strings.HasPrefix(p, `\/`) {
		return true
	}
	if vol := filepath.VolumeName(p); vol != "" {
		if strings.HasPrefix(vol, `\\`) || strings.HasPrefix(vol, `//`) || len(vol) != 2 || vol[1] != ':' {
			return true
		}
	}
	return false
}

func isPathWithinDir(target, dir string) bool {
	rel, err := filepath.Rel(dir, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func canonicalRootPair(root string) (clean, eval string, ok bool) {
	clean = filepath.Clean(strings.TrimSpace(root))
	if clean == "" || clean == "." {
		return "", "", false
	}
	eval, err := filepath.EvalSymlinks(clean)
	if err != nil {
		eval = clean
	}
	return clean, eval, true
}

func (a *App) managedBotImageRoots() (workspaceRoots, absRoots []string) {
	seen := make(map[string]bool)
	add := func(list *[]string, raw string) {
		c := filepath.Clean(strings.TrimSpace(raw))
		if c == "" || c == "." || seen[c] {
			return
		}
		seen[c] = true
		*list = append(*list, c)
	}
	if cwd := a.resolveTerminalCwd(); cwd != "" {
		add(&workspaceRoots, cwd)
	}
	if a.deps.Dir != "" {
		add(&workspaceRoots, a.deps.Dir)
		add(&workspaceRoots, filepath.Join(a.deps.Dir, "media"))
	}
	absRoots = append(absRoots, workspaceRoots...)
	if tmp := os.TempDir(); tmp != "" {
		add(&absRoots, tmp)
	}
	return workspaceRoots, absRoots
}

func (a *App) resolveBotLocalImagePath(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || isUNCOrDevicePath(trimmed) {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "file:") {
		u, err := url.Parse(trimmed)
		if err != nil || !strings.EqualFold(u.Scheme, "file") || u.Host != "" {
			return ""
		}
		if strings.HasPrefix(u.Path, "//") || strings.HasPrefix(u.Path, `\\`) || strings.HasPrefix(u.Path, `/\`) || strings.HasPrefix(u.Path, `\/`) {
			return ""
		}
		p := filepath.FromSlash(u.Path)
		// Windows file:///C:/... leaves a leading slash before drive letter.
		if len(p) >= 3 && (p[0] == '\\' || p[0] == '/') && p[2] == ':' {
			p = p[1:]
		}
		if isUNCOrDevicePath(p) {
			return ""
		}
		trimmed = p
	} else if strings.Contains(trimmed, "://") {
		return ""
	}
	cand := filepath.FromSlash(trimmed)
	if isUNCOrDevicePath(cand) {
		return ""
	}

	workspaceRoots, absRoots := a.managedBotImageRoots()
	if filepath.IsAbs(cand) {
		cleanCand := filepath.Clean(cand)
		containedPre := false
		for _, root := range absRoots {
			cleanRoot, _, ok := canonicalRootPair(root)
			if ok && isPathWithinDir(cleanCand, cleanRoot) {
				containedPre = true
				break
			}
		}
		if !containedPre {
			return ""
		}
		if _, err := os.Lstat(cleanCand); err != nil {
			return ""
		}
		evalCand, err := filepath.EvalSymlinks(cleanCand)
		if err != nil {
			return ""
		}
		containedPost := false
		for _, root := range absRoots {
			_, evalRoot, ok := canonicalRootPair(root)
			if ok && isPathWithinDir(evalCand, evalRoot) {
				containedPost = true
				break
			}
		}
		if !containedPost {
			return ""
		}
		if info, err := os.Stat(evalCand); err != nil || !info.Mode().IsRegular() {
			return ""
		}
		return cleanCand
	}

	for _, root := range workspaceRoots {
		cleanRoot, evalRoot, ok := canonicalRootPair(root)
		if !ok {
			continue
		}
		joined := filepath.Join(cleanRoot, cand)
		if !isPathWithinDir(joined, cleanRoot) {
			continue
		}
		evalJoined, err := filepath.EvalSymlinks(joined)
		if err != nil || !isPathWithinDir(evalJoined, evalRoot) {
			continue
		}
		if info, err := os.Stat(evalJoined); err == nil && info.Mode().IsRegular() {
			return joined
		}
	}
	return ""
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
	case isRemoteImageURL(key):
		if !a.isRemoteImageApproved(key) {
			return botCachedImage{err: errors.New("remote image requires explicit user approval")}
		}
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
		if localPath == "" {
			res = botCachedImage{err: os.ErrNotExist}
			break
		}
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
	if res.err != nil {
		res.expiresAt = cache.currentTime().Add(botImageNegativeCacheTTL)
		return cache.put(key, res)
	}
	return res
}

func (a *App) startBotRemoteImageLoad(rawURL string) {
	key := strings.TrimSpace(rawURL)
	if key == "" || !a.isRemoteImageApproved(key) {
		return
	}
	if a.bot.loadingImages == nil {
		a.bot.loadingImages = make(map[string]bool)
	}
	if a.bot.loadingImages[key] {
		return
	}
	a.bot.loadingImages[key] = true
	go func() {
		_ = a.resolveBotMarkdownImage(key)
		a.postBotUI(func() {
			delete(a.bot.loadingImages, key)
			a.bot.mdServices.Invalidate()
		})
	}()
}

func (a *App) loadBotMarkdownImage(rawURL string) (ui.ImageSource, error) {
	key := strings.TrimSpace(rawURL)
	if isRemoteImageURL(key) && !a.isRemoteImageApproved(key) {
		return nil, errors.New("remote image requires explicit user approval")
	}
	res := a.resolveBotMarkdownImage(key)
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
		if isRemoteImageURL(key) && !a.isRemoteImageApproved(key) {
			return
		}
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

func renderBotImageActionPill(c *ui.Context, pal cds.Palette, icon, label, tooltip string) ui.Element {
	btn := ui.ButtonBase(c).
		Padding(cds.Space2, cds.Space3).
		Radius(cds.RadiusPanel).
		Background(pal.Surface0).
		Border(1, pal.Border).
		Label(label)
	if tooltip != "" {
		btn.Tooltip(tooltip)
	}
	if btn.Hovered() {
		btn.Border(1, pal.BorderStrong)
	}
	cds.InteractiveCursor(btn)
	btn.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			cds.IconView(c, icon, cds.IconSizeSM, pal.TextMuted)
			ui.Text(c, label).FontSize(cds.TextCaption).TextColor(pal.TextMuted).SingleLine()
		})
	})
	return btn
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
			if isRemoteImageURL(item.dest) {
				if !ok || (cached.src == nil && cached.err == nil) {
					host := remoteImageHost(item.dest)
					if !a.isRemoteImageApproved(item.dest) {
						lbl := "加载外部图片 (" + host + ")"
						btn := renderBotImageActionPill(c, pal, "eye", lbl, "点击从 "+host+" 加载外部图片")
						if btn.Clicked() {
							a.approveRemoteImage(item.dest)
							cache.delete(item.dest)
							a.startBotRemoteImageLoad(item.dest)
						}
						continue
					}
					a.startBotRemoteImageLoad(item.dest)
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
				if cached.err != nil || cached.src == nil {
					host := remoteImageHost(item.dest)
					lbl := "图片加载失败，点击重试 (" + host + ")"
					btn := renderBotImageActionPill(c, pal, "refresh", lbl, cached.err.Error())
					if btn.Clicked() {
						cache.delete(item.dest)
						a.startBotRemoteImageLoad(item.dest)
					}
					continue
				}
			} else {
				if !ok {
					cached = a.resolveBotMarkdownImage(item.dest)
				}
				if cached.err != nil || cached.src == nil {
					lbl := "图片加载失败，点击重试"
					tooltip := ""
					if cached.err != nil {
						tooltip = cached.err.Error()
					}
					btn := renderBotImageActionPill(c, pal, "refresh", lbl, tooltip)
					if btn.Clicked() {
						cache.delete(item.dest)
						a.bot.mdServices.Invalidate()
					}
					continue
				}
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
