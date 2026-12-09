package nativeui

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
)

func (a *App) settingsStorageRefresh(c *ui.Context) {
	if a.deps.StorageStatus == nil {
		return
	}
	a.settingsJob(c, "storage-status", func() func() {
		info, err := a.deps.StorageStatus()
		return func() {
			s := &a.settings
			s.storageLoaded = true
			if err != nil {
				s.storageInfoErr = err.Error()
				return
			}
			s.storageInfo = info
			s.storageInfoErr = ""
		}
	})
}

func formatStorageBytes(n int64) string {
	if n <= 0 {
		return ""
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2f GB", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func isWindowsCDrive(dir string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	vol := strings.ToUpper(filepath.VolumeName(filepath.Clean(dir)))
	return vol == "C:"
}

func (a *App) pickStorageDirectory() (string, error) {
	if a.deps.PickStorageDir != nil {
		return a.deps.PickStorageDir()
	}
	if a.deps.PickProjectDir != nil {
		return a.deps.PickProjectDir()
	}
	return "", fmt.Errorf("目录选择器不可用")
}

func (a *App) settingsStorageSection(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if a.deps.StorageStatus != nil && !s.storageLoaded && !s.busy["storage-status"] {
		a.settingsStorageRefresh(c)
	}

	currentDir := strings.TrimSpace(s.storageInfo.CurrentDir)
	if currentDir == "" {
		currentDir = strings.TrimSpace(a.deps.Dir)
	}
	displayPath := currentDir
	if displayPath == "" {
		displayPath = "不可用"
	}

	isCustom := s.storageInfo.IsCustom
	badgeLabel := "默认位置"
	badgeTone := cds.ToneNeutral
	if isCustom {
		badgeLabel = "自定义位置"
		badgeTone = cds.ToneBrand
	} else if isWindowsCDrive(currentDir) {
		badgeLabel = "默认位置 (C 盘)"
		badgeTone = cds.ToneWarning
	}

	subtitleParts := []string{displayPath}
	if sizeText := formatStorageBytes(s.storageInfo.TotalBytes); sizeText != "" {
		subtitleParts = append(subtitleParts, "约 "+sizeText)
	}

	cds.SettingsSection(c, pal, "数据与文档存储位置", "", func() {
		ui.Column(c).FillWidth().Padding(12, 0).Gap(cds.Space2).Children(func() {
			ui.Row(c).FillWidth().Gap(cds.Space3).AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Children(func() {
				ui.Column(c).Grow(1).MinWidth(220).Gap(cds.Space1).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Wrap().Children(func() {
						ui.Text(c, "数据目录").
							FontSize(cds.TextFootnote).
							FontWeight(500).
							TextColor(pal.TextPrimary).
							SingleLine()
						if currentDir != "" {
							cds.Badge(c, pal, badgeLabel, badgeTone)
						}
					})
					ui.Text(c, strings.Join(subtitleParts, " · ")).
						FontSize(cds.TextCaption).
						LineHeight(1.45).
						TextColor(pal.TextMuted)
				})

				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space2).Wrap().Children(func() {
					if settingsIconAction(c, pal, "folder-open", "打开目录", cds.ButtonSecondary, currentDir == "" || a.deps.ShowInFolder == nil) {
						if err := a.deps.ShowInFolder(currentDir); err != nil {
							s.setCategoryError(0, "打开数据目录失败："+err.Error())
						} else {
							s.clearCategoryError()
						}
					}

					migrateLabel := "更改位置并迁移..."
					if s.busy["migrate"] {
						migrateLabel = "正在迁移…"
					}
					canPick := a.deps.PickStorageDir != nil || a.deps.PickProjectDir != nil
					migrateDisabled := s.busy["migrate"] || a.deps.MigrateDataDir == nil || !canPick
					if settingsIconAction(c, pal, "upload", migrateLabel, cds.ButtonSecondary, migrateDisabled) {
						target, err := a.pickStorageDirectory()
						if err != nil {
							s.setCategoryError(0, "选择存储位置失败："+err.Error())
						} else if strings.TrimSpace(target) != "" {
							s.clearCategoryError()
							s.confirm = "migrate"
							s.confirmTarget = target
						}
					}

					if isCustom && a.deps.ResetDataDir != nil {
						if settingsIconAction(c, pal, "rotate-ccw", "恢复默认位置", cds.ButtonGhost, s.busy["migrate"]) {
							s.clearCategoryError()
							s.confirm = "reset-storage"
							s.confirmTarget = s.storageInfo.DefaultDir
						}
					}
				})
			})

			if s.busy["migrate"] {
				ui.Row(c).
					FillWidth().
					Padding(cds.Space2, cds.Space3).
					Radius(cds.RadiusBtn).
					Background(pal.BrandSubtle).
					Border(1, pal.Brand.Alpha(0.35)).
					AlignItems(ui.Center).
					Gap(cds.Space2).
					Children(func() {
						cds.StatusDot(c, pal, cds.StatusRunning)
						ui.Text(c, "正在迁移全部数据与文档并进行完整性校验，完成后将自动重启应用…").
							FontSize(cds.TextCaption).
							LineHeight(1.45).
							TextColor(pal.TextPrimary).
							Grow(1)
					})
			}
		})
	})
}

func (a *App) settingsResetDataDir(c *ui.Context) {
	if a.deps.ResetDataDir == nil {
		return
	}
	a.settingsJob(c, "migrate", func() func() {
		err := a.deps.ResetDataDir(context.Background())
		return func() {
			if err != nil {
				a.settings.setCategoryError(0, "恢复默认存储位置失败："+err.Error())
				a.Notify("恢复默认位置失败")
			} else {
				a.settings.clearCategoryError()
				a.Notify("已恢复默认存储位置，正在重启")
			}
		}
	})
}
