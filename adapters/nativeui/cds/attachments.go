package cds

import (
	"container/list"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	"tangbao/agent"
)

const maxAttachmentPreviewCacheEntries = 64

type cachedAttachmentPreview struct {
	isImage bool
	bmp     *ui.Bitmap
}

type attachmentPreviewCacheEntry struct {
	key string
	val cachedAttachmentPreview
}

type boundedAttachmentPreviewCache struct {
	mu      sync.Mutex
	cap     int
	order   *list.List
	entries map[string]*list.Element
}

func newBoundedAttachmentPreviewCache(capacity int) *boundedAttachmentPreviewCache {
	if capacity <= 0 {
		capacity = maxAttachmentPreviewCacheEntries
	}
	return &boundedAttachmentPreviewCache{
		cap:     capacity,
		order:   list.New(),
		entries: make(map[string]*list.Element, capacity),
	}
}

func (c *boundedAttachmentPreviewCache) get(key string) (cachedAttachmentPreview, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*attachmentPreviewCacheEntry).val, true
	}
	return cachedAttachmentPreview{}, false
}

func (c *boundedAttachmentPreviewCache) put(key string, val cachedAttachmentPreview) cachedAttachmentPreview {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*attachmentPreviewCacheEntry).val
	}
	el := c.order.PushFront(&attachmentPreviewCacheEntry{key: key, val: val})
	c.entries[key] = el
	for c.order.Len() > c.cap {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*attachmentPreviewCacheEntry).key)
	}
	return val
}

func (c *boundedAttachmentPreviewCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

var msgAttachmentPreviewCache = newBoundedAttachmentPreviewCache(maxAttachmentPreviewCacheEntries)

func loadMessageAttachmentPreview(path string) cachedAttachmentPreview {
	key := strings.TrimSpace(path)
	if key == "" {
		return cachedAttachmentPreview{}
	}
	if v, ok := msgAttachmentPreviewCache.get(key); ok {
		return v
	}
	var out cachedAttachmentPreview
	if info, err := os.Stat(key); err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= 8*1024*1024 {
		if data, err := os.ReadFile(key); err == nil && imageMediaType(data) != "" {
			if bmp, err := ui.DecodeBitmap(data); err == nil && bmp != nil {
				out = cachedAttachmentPreview{isImage: true, bmp: bmp}
			}
		}
	}
	return msgAttachmentPreviewCache.put(key, out)
}

func looksLikeImagePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	default:
		return false
	}
}

// renderMessageAttachments renders image thumbnails (with click-to-enlarge
// lightbox) and compact file pills inside a sent user message bubble.
func renderMessageAttachments(c *ui.Context, pal Palette, host ui.Element, files []agent.Attachment) {
	if len(files) == 0 {
		return
	}
	type imgEntry struct {
		path string
		bmp  *ui.Bitmap
	}
	var images []imgEntry
	var docs []agent.Attachment
	for _, f := range files {
		if strings.TrimSpace(f.Path) == "" {
			continue
		}
		prev := loadMessageAttachmentPreview(f.Path)
		if prev.isImage && prev.bmp != nil {
			images = append(images, imgEntry{path: f.Path, bmp: prev.bmp})
		} else {
			docs = append(docs, f)
		}
	}
	if len(images) == 0 && len(docs) == 0 {
		return
	}

	previewIdx := ui.Local(host, "msg-img-preview", func() int { return -1 })

	if len(images) > 0 {
		ui.Row(c).Wrap().Gap(6).Children(func() {
			for i, img := range images {
				idx := i
				c.Key("msg-img:" + strconv.Itoa(i) + ":" + img.path)
				thumbSize := float32(92)
				if len(images) == 1 {
					thumbSize = 132
				}
				btn := ui.ButtonBase(c).
					Size(thumbSize, thumbSize).
					Radius(RadiusBtn).
					Background(pal.Surface1).
					Border(1, pal.Border).
					Clip().
					Shrink(0).
					Label("预览图片 " + strconv.Itoa(i+1))
				if btn.Hovered() {
					btn.Border(1, pal.BorderStrong).Shadow(0, 2, 8, 0, pal.ShadowSM)
				}
				btn.FocusRing(true)
				btn.Children(func() {
					ui.Image(c, img.bmp).Fill().Fit(ui.Cover)
				})
				imgPath := img.path
				btn.ContextMenu(func(m *ui.Menu) {
					if m.Item("预览图片").Chosen() {
						*previewIdx = idx
					}
					if m.Item("复制图片").Chosen() {
						_ = CopyImageFileToClipboard(imgPath)
					}
					if m.Item("复制文件路径").Chosen() {
						c.WriteClipboard(imgPath)
					}
				})
				if btn.Clicked() {
					*previewIdx = idx
				}
			}
		})
	}

	if len(docs) > 0 {
		ui.Row(c).Wrap().Gap(6).Children(func() {
			for i, f := range docs {
				c.Key("msg-file:" + strconv.Itoa(i) + ":" + f.Path)
				name := filepath.Base(f.Path)
				filePath := f.Path
				icon := "file"
				if looksLikeImagePath(f.Path) {
					icon = "eye"
				}
				row := ui.Row(c).
					MaxWidth(240).
					Padding(3, 8).
					Gap(5).
					Radius(RadiusBtnXS).
					AlignItems(ui.Center).
					Background(pal.Surface0.Alpha(0.75)).
					Border(1, pal.Border).
					Children(func() {
						IconView(c, icon, IconSizeXS, pal.TextMuted)
						ui.Text(c, name).
							FontSize(TextMicro).
							TextColor(pal.TextSecondary).
							SingleLine().
							MinWidth(0).
							Shrink(1)
					})
				row.ContextMenu(func(m *ui.Menu) {
					if m.Item("复制文件路径").Chosen() {
						c.WriteClipboard(filePath)
					}
				})
			}
		})
	}

	if *previewIdx >= 0 && *previewIdx < len(images) {
		open := true
		ImageLightboxWithPath(c, pal, &open, images[*previewIdx].bmp, images[*previewIdx].path)
		if !open {
			*previewIdx = -1
		}
	}
}
