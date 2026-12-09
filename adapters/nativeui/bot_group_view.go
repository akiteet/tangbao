package nativeui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/group"
	"tangbao/internal/tangma"
)

type botGroupState struct {
	sharedContext, instructions, workingDir, relayLimit string
	routingMode                                         string
	recentWindow                                        int
	maxResponders                                       int
	maxTurnTokens                                       int
	advancedOpen                                        bool
	clearConfirm                                        bool
	active                                              string
	rooms                                               []group.Group
	threads                                             map[string]*botGroupThread
	editingID, deleteID, name, admin                    string
	createOpen                                          bool
	contextOpen                                         bool
	selected                                            map[string]bool
	memberOrder                                         []string
}

type botGroupThread struct {
	quotes                                   draftQuotes
	plan                                     []botPlanItem
	draft, stream                            string
	attachments                              cds.ComposerAttachments
	stats                                    cds.ContextStats
	reportedTurnTokens                       int
	liveInput                                int
	liveCacheRead                            int
	liveCacheWrite                           int
	turnInput, turnCacheRead, turnCacheWrite int
	mentionIndex                             int
	mentionKey                               string
	mentionDismissed, revealMention          bool
	focusDraft                               bool
	caret                                    int
	messages                                 []group.GroupMessage
	list                                     ui.ListState
	cancel                                   context.CancelFunc
	runDone                                  <-chan struct{}
	runSeq                                   uint64
	stopping                                 bool
	live                                     botThread
	thinking                                 map[string]*bool
	processOpen                              map[string]bool
}

func (a *App) reloadBotGroups() {
	if a.deps.Groups == nil {
		return
	}
	rooms, err := a.deps.Groups.Store().List()
	if err != nil {
		a.Notify("读取群组失败：" + err.Error())
		return
	}
	a.bot.groups.rooms = rooms
	a.applyGroupOrder()
}

func (a *App) activeBotGroup() (group.Group, bool) {
	for _, room := range a.bot.groups.rooms {
		if room.ID == a.bot.groups.active {
			return room, true
		}
	}
	return group.Group{}, false
}

func (a *App) resolveGroupContextWindow(id string) int {
	for _, room := range a.bot.groups.rooms {
		if room.ID == id {
			for _, bz := range a.bot.baozis {
				if bz.Spec.Slug == room.AdminID {
					return a.resolveBaoziContextWindow(bz.Spec)
				}
			}
			break
		}
	}
	return botDefaultContextWindow
}

func estimateGroupMessages(messages []group.GroupMessage, window int) int {
	if len(messages) == 0 {
		return 0
	}
	if window <= 0 {
		window = botDefaultContextWindow
	}
	raw := make([]agent.Message, 0, len(messages))
	for _, m := range messages {
		am := agent.Message{
			Role:        m.Role,
			Content:     m.Content,
			Reasoning:   m.Reasoning,
			Attachments: m.Attachments,
		}
		for _, tc := range m.Tools {
			am.ToolCalls = append(am.ToolCalls, agent.ToolCall{ID: tc.ID, Name: tc.Name, Input: tc.Arguments})
		}
		raw = append(raw, am)
		for _, tc := range m.Tools {
			if tc.Output != "" {
				raw = append(raw, agent.Message{Role: "tool", ToolCallID: tc.ID, ToolName: tc.Name, Content: tc.Output})
			}
		}
	}
	return agent.EstimateContext(raw, window).Tokens
}

func isCompactionSystemText(text string) bool {
	t := strings.TrimSpace(text)
	return t == "" || t == "此前对话已压缩为上下文摘要"
}

func (a *App) selectBotGroup(id string) {
	g := &a.bot.groups
	if g.threads == nil {
		g.threads = make(map[string]*botGroupThread)
	}
	if g.threads[id] == nil {
		messages, err := a.deps.Groups.Store().ListMessages(id)
		if err != nil {
			a.Notify("读取群聊失败：" + err.Error())
			return
		}
		th := &botGroupThread{
			messages: messages, thinking: make(map[string]*bool), list: ui.ListState{FollowEnd: true},
		}
		for _, msg := range messages {
			th.recordUsage(msg)
			th.restorePlan(msg)
			for _, w := range msg.Widgets {
				if w.Kind == events.WidgetKindADETask {
					a.ensureADECardHydrated(w.TaskID, w.SessionID)
				}
			}
		}
		if th.stats.Window <= 0 {
			th.stats.Window = a.resolveGroupContextWindow(id)
		}
		th.stats.HasContextData = th.stats.Window > 0
		if th.stats.Used == 0 && len(messages) > 0 {
			th.stats.Used = estimateGroupMessages(messages, th.stats.Window)
		}
		g.threads[id] = th
	} else {
		th := g.threads[id]
		if th.stats.Window <= 0 {
			th.stats.Window = a.resolveGroupContextWindow(id)
		}
		th.stats.HasContextData = th.stats.Window > 0
		if th.stats.Used == 0 && len(th.messages) > 0 {
			th.stats.Used = estimateGroupMessages(th.messages, th.stats.Window)
		}
	}
	wasGroupDrawer := a.bot.drawer == botDrawerGroup && a.bot.drawerOpen
	if g.active != id {
		if wasGroupDrawer {
			a.bot.showDiff = false
			a.bot.resetDiff()
			a.bot.files.closePreview()
			a.bot.files.projectDir = ""
			a.bot.files.treeLoading = false
		} else {
			a.resetBotWorkspaceTools()
		}
	}
	g.active = id
	g.threads[id].list.ScrollToEnd()
	if wasGroupDrawer {
		for _, room := range g.rooms {
			if room.ID == id {
				a.syncBotGroupForm(room)
				break
			}
		}
	}
}

func (a *App) activeBotGroupRoom() (group.Group, bool) {
	id := a.bot.groups.active
	if id == "" {
		return group.Group{}, false
	}
	for _, rm := range a.bot.groups.rooms {
		if rm.ID == id {
			return rm, true
		}
	}
	return group.Group{}, false
}

func (a *App) groupMemberName(slug string) string {
	for _, bz := range a.bot.baozis {
		if bz.Spec.Slug == slug {
			return bz.DisplayName
		}
	}
	return slug
}

func (a *App) resetBotWorkspaceTools() {
	a.closeBotDrawer()
	a.bot.showDiff = false
	a.bot.resetDiff()
	a.bot.files.closePreview()
	a.bot.files.projectDir = ""
	a.bot.files.treeLoading = false
}

func (a *App) groupBusy(id string) bool {
	th := a.bot.groups.threads[id]
	return (th != nil && th.cancel != nil) || a.deps.Groups.IsRunning(id)
}

func (a *App) editBotGroup(room group.Group) {
	g := &a.bot.groups
	if g.active != room.ID {
		a.selectBotGroup(room.ID)
		if g.active != room.ID {
			return
		}
	}
	a.openBotDrawer(botDrawerGroup)
	a.syncBotGroupForm(room)
}

func (a *App) syncBotGroupForm(room group.Group) {
	g := &a.bot.groups
	g.sharedContext = room.SharedContext
	g.instructions, g.workingDir, g.relayLimit = room.Instructions, room.WorkingDir, ""
	if room.MaxRelayDepth > 0 {
		g.relayLimit = strconv.Itoa(room.MaxRelayDepth)
	}
	g.routingMode = room.RoutingMode
	if g.routingMode == "" {
		g.routingMode = group.RoutingAdmin
	}
	g.recentWindow = room.RecentWindow
	g.maxResponders = room.MaxRespondersPerTurn
	g.maxTurnTokens = room.MaxTurnTokens
	g.advancedOpen = false
	g.clearConfirm = false
	g.contextOpen = false
	g.editingID, g.name, g.admin, g.createOpen = room.ID, room.Name, room.AdminID, false
	g.selected = make(map[string]bool, len(room.Members))
	g.memberOrder = make([]string, 0, len(room.Members))
	for _, slug := range room.Members {
		g.selected[slug] = true
		g.memberOrder = append(g.memberOrder, slug)
	}
}

func (a *App) openCreateBotGroup() {
	g := &a.bot.groups
	if a.bot.drawer == botDrawerGroup {
		a.closeBotDrawer()
	}
	g.editingID = ""
	g.sharedContext, g.instructions, g.workingDir, g.relayLimit = "", "", "", ""
	g.routingMode = group.RoutingAdmin
	g.recentWindow = 0
	g.maxResponders = 0
	g.maxTurnTokens = 0
	g.advancedOpen = false
	g.clearConfirm = false
	g.createOpen, g.name, g.admin = true, "", a.bot.activeBaozi
	g.selected = make(map[string]bool)
	g.memberOrder = nil
	if g.admin != "" {
		g.selected[g.admin] = true
		g.memberOrder = []string{g.admin}
	}
}

func (a *App) submitBotGroup() {
	g := &a.bot.groups
	var members []string
	seen := make(map[string]bool, len(g.selected))
	for _, slug := range g.memberOrder {
		if g.selected[slug] && !seen[slug] {
			members = append(members, slug)
			seen[slug] = true
		}
	}
	for _, bz := range a.bot.baozis {
		if g.selected[bz.Spec.Slug] && !seen[bz.Spec.Slug] {
			members = append(members, bz.Spec.Slug)
			seen[bz.Spec.Slug] = true
		}
	}
	store := a.deps.Groups.Store()
	name := strings.TrimSpace(g.name)
	sharedContext := strings.TrimSpace(g.sharedContext)
	instructions := strings.TrimSpace(g.instructions)
	workingDir := strings.TrimSpace(g.workingDir)
	relayDepth := 0
	if trimmed := strings.TrimSpace(g.relayLimit); trimmed != "" {
		if n, err := strconv.Atoi(trimmed); err == nil && n >= 0 {
			relayDepth = n
		}
	}
	routingMode := g.routingMode
	if routingMode == "" {
		routingMode = group.RoutingAdmin
	}
	if g.editingID != "" {
		if a.groupBusy(g.editingID) {
			a.Notify("请在群组回复完成后保存")
			return
		}
		room, err := store.Get(g.editingID)
		if err != nil {
			a.Notify("读取群组失败：" + err.Error())
			return
		}
		changedWorkspace := room.AdminID != g.admin || room.WorkingDir != workingDir
		room.Name, room.AdminID, room.Members = name, g.admin, members
		room.SharedContext = sharedContext
		room.Instructions = instructions
		room.WorkingDir = workingDir
		room.RoutingMode = routingMode
		room.MaxRelayDepth = relayDepth
		room.MaxRespondersPerTurn = g.maxResponders
		room.MaxTurnTokens = g.maxTurnTokens
		room.RecentWindow = g.recentWindow
		if err := store.Update(room); err != nil {
			a.Notify("保存群组失败：" + err.Error())
			return
		}
		if room.ID == g.active && changedWorkspace {
			a.resetBotWorkspaceTools()
		}
		a.closeBotDrawer()
		g.editingID = ""
		g.clearConfirm = false
		a.reloadBotGroups()
		return
	}
	id := strings.ToLower(rand.Text())
	now := time.Now().UTC()
	room := group.Group{
		ID:                   id,
		Name:                 name,
		AdminID:              g.admin,
		Members:              members,
		SharedContext:        sharedContext,
		Instructions:         instructions,
		WorkingDir:           workingDir,
		RoutingMode:          routingMode,
		MaxRelayDepth:        relayDepth,
		MaxRespondersPerTurn: g.maxResponders,
		MaxTurnTokens:        g.maxTurnTokens,
		RecentWindow:         g.recentWindow,
		CreatedAt:            now,
	}
	if err := store.Create(room); err != nil {
		a.Notify("创建群组失败：" + err.Error())
		return
	}
	g.createOpen = false
	a.reloadBotGroups()
	a.selectBotGroup(id)
}

func (a *App) clearBotGroupHistory(id string) {
	if id == "" || a.groupBusy(id) {
		return
	}
	store := a.deps.Groups.Store()
	if err := store.ClearMessages(id); err != nil {
		a.Notify("清空群聊记录失败：" + err.Error())
		return
	}
	if room, err := store.Get(id); err == nil {
		room.Summary = ""
		room.SummarizedCount = 0
		_ = store.Update(room)
	}
	if th := a.bot.groups.threads[id]; th != nil {
		th.messages = nil
		th.plan = nil
		th.stream = ""
		th.stats = cds.ContextStats{}
		th.reportedTurnTokens = 0
	}
	a.bot.groups.clearConfirm = false
	a.reloadBotGroups()
	a.Notify("已清空群聊记录")
}

func (a *App) renderBotGroupSidebarRow(c *ui.Context, pal cds.Palette, room group.Group) {
	status := cds.StatusReady
	if a.deps.Groups.IsRunning(room.ID) {
		status = cds.StatusRunning
	}
	preview := fmt.Sprintf("主理 %s · %d 位成员", a.groupMemberName(room.AdminID), len(room.Members))
	if gth := a.bot.groups.threads[room.ID]; gth != nil {
		if len(gth.messages) > 0 {
			for i := len(gth.messages) - 1; i >= 0; i-- {
				if p := formatSocialPreview(gth.messages[i].Content); p != "" {
					sender := strings.TrimSpace(a.groupMemberName(gth.messages[i].Sender))
					if gth.messages[i].Role == "user" || sender == "" {
						sender = "我"
					}
					preview = sender + ": " + p
					break
				}
			}
		} else if p := formatSocialPreview(gth.stream); p != "" {
			if sp := strings.TrimSpace(a.deps.Groups.ActiveSpeaker(room.ID)); sp != "" {
				preview = a.groupMemberName(sp) + ": " + p
			} else {
				preview = p
			}
		}
	}
	badge := fmt.Sprintf("%d人", len(room.Members))
	botSocialCardRow(c, pal, room.Name, badge, preview, "", func() {
		a.renderGroupCollageAvatar(c, pal, room, 40)
	}, a.bot.groups.active == room.ID, status, func() { a.selectBotGroup(room.ID) }, func() {
		if a.miniIconAction(c, pal, "edit", "编辑群组 "+room.Name, false).Clicked() {
			a.editBotGroup(room)
		}
		if a.miniIconAction(c, pal, "trash", "删除群组 "+room.Name, true).Clicked() {
			a.bot.groups.deleteID = room.ID
		}
	}).ContextMenu(func(m *ui.Menu) {
		if m.Item("群组设置").Chosen() {
			a.editBotGroup(room)
		}
		if m.Item("打开群聊").Chosen() {
			a.selectBotGroup(room.ID)
		}
		if m.Item("删除群组…").Chosen() {
			a.bot.groups.deleteID = room.ID
		}
		if m.Item("复制群组名称").Chosen() {
			c.WriteClipboard(room.Name)
		}
	})
}

func (a *App) renderBotGroupModals(c *ui.Context, pal cds.Palette) {
	g := &a.bot.groups
	if g.createOpen {
		cds.ModalShellSized(c, pal, &g.createOpen, "新建群组", 460, 0, func() {
			_, winH := c.Size()
			maxBody := float32(460)
			if winH > 0 {
				maxBody = max(180, winH-180)
			}
			ui.Scroll(c).FillWidth().MaxHeight(maxBody).Shrink(1).MinHeight(0).MinWidth(0).Gap(cds.Space3).Children(func() {
				a.renderBotGroupFormFields(c, pal)
			})
			a.renderBotGroupFormFooter(c, pal, "创建群组")
		})
	}
	if g.deleteID != "" {
		open := true
		cds.ModalShellSized(c, pal, &open, "删除群组", 390, 0, func() {
			ui.Text(c, "删除后将移除该群组及其聊天记录。").FontSize(cds.TextCaption).TextColor(pal.TextSecondary)
			running := a.deps.Groups.IsRunning(g.deleteID)
			if th := g.threads[g.deleteID]; th != nil && th.cancel != nil {
				running = true
			}
			ui.Row(c).FillWidth().Justify(ui.End).Gap(cds.Space2).Margin(cds.Space2, 0, 0, 0).Children(func() {
				if cds.Button(c, pal, "取消", cds.ButtonGhost).Clicked() {
					open = false
				}
				if cds.Button(c, pal, "确认删除", cds.ButtonGhostDanger).Disabled(running).Clicked() {
					id := g.deleteID
					if err := a.deps.Groups.Store().Delete(id); err != nil {
						a.Notify("删除群组失败：" + err.Error())
						return
					}
					delete(g.threads, id)
					if g.editingID == id {
						g.editingID = ""
					}
					if g.active == id {
						a.resetBotWorkspaceTools()
						g.active = ""
					}
					a.reloadBotGroups()
					open = false
				}
			})
		})
		if !open {
			g.deleteID = ""
		}
	}
}

func routingModeShortLabel(mode string) string {
	switch mode {
	case group.RoutingMentionOnly:
		return "仅 @直达"
	case group.RoutingAllMembers:
		return "全员轮流"
	default:
		return "主理路由"
	}
}

func (a *App) botGroupFormDirty() bool {
	g := &a.bot.groups
	if g.editingID == "" {
		return false
	}
	var saved group.Group
	found := false
	for _, r := range g.rooms {
		if r.ID == g.editingID {
			saved = r
			found = true
			break
		}
	}
	if !found {
		return false
	}
	if strings.TrimSpace(g.name) != saved.Name ||
		g.admin != saved.AdminID ||
		g.sharedContext != saved.SharedContext ||
		g.instructions != saved.Instructions ||
		strings.TrimSpace(g.workingDir) != saved.WorkingDir ||
		g.recentWindow != saved.RecentWindow ||
		g.maxResponders != saved.MaxRespondersPerTurn ||
		g.maxTurnTokens != saved.MaxTurnTokens {
		return true
	}
	curMode := g.routingMode
	if curMode == "" {
		curMode = group.RoutingAdmin
	}
	savedMode := saved.RoutingMode
	if savedMode == "" {
		savedMode = group.RoutingAdmin
	}
	if curMode != savedMode {
		return true
	}
	savedRelay := ""
	if saved.MaxRelayDepth > 0 {
		savedRelay = strconv.Itoa(saved.MaxRelayDepth)
	}
	if strings.TrimSpace(g.relayLimit) != savedRelay {
		return true
	}
	var curMembers []string
	for _, id := range g.memberOrder {
		if g.selected[id] {
			curMembers = append(curMembers, id)
		}
	}
	if len(curMembers) != len(saved.Members) {
		return true
	}
	for i := range curMembers {
		if curMembers[i] != saved.Members[i] {
			return true
		}
	}
	return false
}

type groupMemberDrag struct{ Index int }

func (a *App) renderBotGroupFormFields(c *ui.Context, pal cds.Palette) {
	g := &a.bot.groups
	busy := g.editingID != "" && a.groupBusy(g.editingID)
	if g.selected == nil {
		g.selected = make(map[string]bool)
	}

	toggleMember := func(id string, on bool) {
		g.selected[id] = !on
		if g.selected[id] {
			found := false
			for _, existing := range g.memberOrder {
				if existing == id {
					found = true
					break
				}
			}
			if !found {
				g.memberOrder = append(g.memberOrder, id)
			}
		} else {
			filtered := g.memberOrder[:0]
			for _, existing := range g.memberOrder {
				if existing != id {
					filtered = append(filtered, existing)
				}
			}
			g.memberOrder = filtered
		}
		if g.selected[id] && g.admin == "" {
			g.admin = id
		} else if !g.selected[g.admin] {
			g.admin = ""
			for _, member := range a.bot.baozis {
				if g.selected[member.Spec.Slug] {
					g.admin = member.Spec.Slug
					break
				}
			}
		}
	}

	baoziBySlug := make(map[string]botBaoziEntry, len(a.bot.baozis))
	for _, bz := range a.bot.baozis {
		baoziBySlug[bz.Spec.Slug] = bz
	}
	var orderedSelected []botBaoziEntry
	seenSel := make(map[string]bool)
	for _, id := range g.memberOrder {
		if g.selected[id] && !seenSel[id] {
			if bz, ok := baoziBySlug[id]; ok {
				orderedSelected = append(orderedSelected, bz)
				seenSel[id] = true
			}
		}
	}
	for _, bz := range a.bot.baozis {
		if g.selected[bz.Spec.Slug] && !seenSel[bz.Spec.Slug] {
			orderedSelected = append(orderedSelected, bz)
			g.memberOrder = append(g.memberOrder, bz.Spec.Slug)
			seenSel[bz.Spec.Slug] = true
		}
	}
	if len(orderedSelected) > 0 && !g.selected[g.admin] {
		g.admin = orderedSelected[0].Spec.Slug
	}

	renderNameAndMembers := func(unified bool) {
		// Name
		ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
			ui.Text(c, "名称").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
			ui.TextInput(c, &g.name).Label("群组名称").Placeholder("输入群组名称").FillWidth()
		})

		if unified {
			ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Text(c, "成员").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
					ui.Text(c, fmt.Sprintf("已加入 %d 位", len(orderedSelected))).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
				})
				ui.Column(c).FillWidth().Gap(4).Children(func() {
					for _, bz := range orderedSelected {
						id := bz.Spec.Slug
						c.Key("unified-member:" + id)
						isAdmin := g.admin == id
						row := ui.Row(c).FillWidth().Height(36).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
							settingsGripHandle(c, pal, "拖动排序", "拖动排序 "+bz.DisplayName)
							baoziAvatarSized(c, pal, bz.Spec.Avatar, id, bz.DisplayName, 22)
							ui.Text(c, bz.DisplayName).Grow(1).MinWidth(0).FontSize(cds.TextCaption).FontWeight(500).TextColor(pal.TextPrimary).SingleLine()
							if isAdmin {
								cds.Badge(c, pal, "主理", cds.ToneBrand)
							} else {
								if cds.IconAction(c, pal, "star", "设为主理", cds.ButtonGhost, cds.ButtonXS).Disabled(busy).Label("设为主理 " + bz.DisplayName).Clicked() {
									g.admin = id
								}
							}
							if cds.IconButtonSized(c, pal, "x", "移除 "+bz.DisplayName, cds.ButtonHeightXS, false).Disabled(busy || len(orderedSelected) < 2).Clicked() {
								toggleMember(id, true)
							}
						})
						if !busy {
							idx := slices.Index(g.memberOrder, id)
							if from, to, ok := handleRowDragReorder(row, pal, idx, groupMemberDrag{idx}, func(p groupMemberDrag) int { return p.Index }); ok {
								g.memberOrder = reorderSlice(g.memberOrder, from, to)
							}
						}
					}
				})
				var unselected []botBaoziEntry
				for _, bz := range a.bot.baozis {
					if !g.selected[bz.Spec.Slug] {
						unselected = append(unselected, bz)
					}
				}
				if len(unselected) > 0 {
					ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
						ui.Text(c, "添加成员").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
						ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
							for _, bz := range unselected {
								id := bz.Spec.Slug
								c.Key("add-member:" + id)
								pill := ui.ButtonBase(c).Height(26).Padding(0, 10, 0, 5).Radius(13).Gap(6).AlignItems(ui.Center).Disabled(busy).Label("选择成员 " + bz.DisplayName)
								pill.Background(pal.Surface0).Border(1, pal.Border).Children(func() {
									baoziAvatarSized(c, pal, bz.Spec.Avatar, id, bz.DisplayName, 16)
									ui.Text(c, bz.DisplayName).FontSize(cds.TextMicro).TextColor(pal.TextSecondary).SingleLine()
									cds.IconView(c, "plus", cds.IconSizeXS, pal.TextMuted)
								})
								if !busy && pill.Clicked() {
									toggleMember(id, false)
								}
							}
						})
					})
				}
			})
			return
		}

		// Compact pill layout for Create Group modal
		ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, "成员").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
				ui.Text(c, fmt.Sprintf("已选 %d", len(orderedSelected))).Font(cds.FontMono).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
			})
			ui.Scroll(c).FillWidth().MaxHeight(140).Children(func() {
				ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
					for _, bz := range a.bot.baozis {
						id := bz.Spec.Slug
						c.Key("member-pill:" + id)
						on := g.selected[id]
						pill := ui.ButtonBase(c).
							Height(28).
							Padding(0, 10, 0, 5).
							Radius(14).
							Gap(6).
							AlignItems(ui.Center).
							Checked(on).
							Disabled(busy).
							Label("选择成员 " + bz.DisplayName)

						bg := pal.Surface0
						border := pal.Border
						fg := pal.TextSecondary
						weight := 400
						if on {
							bg = pal.BrandSubtle
							border = pal.Brand.Alpha(0.5)
							fg = pal.TextPrimary
							weight = 500
						} else if pill.Hovered() && !busy {
							bg = pal.SurfaceHover
							fg = pal.TextPrimary
						}
						pill.Background(bg).Border(1, border)
						pill.Children(func() {
							baoziAvatarSized(c, pal, bz.Spec.Avatar, id, bz.DisplayName, 18)
							ui.Text(c, bz.DisplayName).FontSize(cds.TextCaption).FontWeight(weight).TextColor(fg).SingleLine()
							if on {
								cds.IconView(c, "check", cds.IconSizeXS, pal.Brand)
							}
						})
						if !busy && pill.Clicked() {
							toggleMember(id, on)
						}
					}
				})
			})
		})

		if len(orderedSelected) >= 1 {
			ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
				ui.Text(c, "主理包子").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
				ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
					for _, bz := range orderedSelected {
						id := bz.Spec.Slug
						c.Key("admin-pill:" + id)
						isAdmin := g.admin == id
						pill := ui.ButtonBase(c).
							Height(26).
							Padding(0, 9, 0, 5).
							Radius(13).
							Gap(5).
							AlignItems(ui.Center).
							Checked(isAdmin).
							Disabled(busy).
							Label("设为主理 " + bz.DisplayName)

						bg := ui.Transparent
						border := pal.Border
						fg := pal.TextSecondary
						weight := 400
						if isAdmin {
							bg = pal.BrandSubtle
							border = pal.Brand.Alpha(0.6)
							fg = pal.TextPrimary
							weight = 500
						} else if pill.Hovered() && !busy {
							bg = pal.SurfaceHover
							fg = pal.TextPrimary
						}
						pill.Background(bg).Border(1, border)
						pill.Children(func() {
							baoziAvatarSized(c, pal, bz.Spec.Avatar, id, bz.DisplayName, 16)
							ui.Text(c, bz.DisplayName).FontSize(cds.TextMicro).FontWeight(weight).TextColor(fg).SingleLine()
						})
						if !busy && pill.Clicked() {
							g.admin = id
						}
					}
				})
			})
		}
	}

	renderContextInputs := func() {
		ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(4).Children(func() {
					ui.Text(c, "群组上下文").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)

				})
				ui.Column(c).
					FillWidth().
					Padding(cds.Space2, cds.Space3).
					Radius(cds.RadiusBtn).
					Background(pal.Surface0).
					Border(1, pal.Border).
					Children(func() {
						ui.TextAreaBase(c, &g.sharedContext).
							Label("群组共享上下文").
							Placeholder("填写项目背景、技术栈、术语约定或共享约束").
							PlaceholderColor(pal.TextMuted).
							FillWidth().
							Lines(2, 5).
							FontSize(cds.TextCaption).
							TextColor(pal.TextPrimary).
							FocusRing(false)
					})
			})

			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Text(c, "协作目标").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
				ui.Column(c).
					FillWidth().
					Padding(cds.Space2, cds.Space3).
					Radius(cds.RadiusBtn).
					Background(pal.Surface0).
					Border(1, pal.Border).
					Children(func() {
						ui.TextAreaBase(c, &g.instructions).
							Label("群组协作目标").
							Placeholder("描述群聊分工、评审标准或输出格式").
							PlaceholderColor(pal.TextMuted).
							FillWidth().
							Lines(1, 3).
							FontSize(cds.TextCaption).
							TextColor(pal.TextPrimary).
							FocusRing(false)
					})
			})
		})
	}

	renderRoutingSection := func() {
		ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {

			activeMode := g.routingMode
			if activeMode == "" {
				activeMode = group.RoutingAdmin
			}
			type modeOpt struct {
				id, label, desc string
			}
			modes := []modeOpt{
				{group.RoutingAdmin, "主理路由", "未 @ 时由主理统筹，支持成员间 @ 接力"},
				{group.RoutingMentionOnly, "仅 @直达", "优先响应被 @ 成员，不自动转发后续接力"},
				{group.RoutingAllMembers, "全员轮流", "未 @ 时按成员顺序轮答，支持 @ 接力"},
			}
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Text(c, "发言模式").FontSize(cds.TextMicro).TextColor(pal.TextMuted)

				cds.SegmentedTrack(c, pal, func() {
					for _, m := range modes {
						c.Key("route-mode:" + m.id)
						if cds.SegmentedOption(c, pal, m.label, activeMode == m.id, busy).Grow(1).MinWidth(0).Tooltip(m.desc).Clicked() {
							g.routingMode = m.id
						}
					}
				}).FillWidth()
			})

			ui.Column(c).FillWidth().Gap(2).Children(func() {
				ui.Text(c, "单轮最多回复数").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
				type respOpt struct {
					val   int
					label string
				}
				responders := []respOpt{
					{0, "不限"},
					{1, "1 次"},
					{2, "2 次"},
					{3, "3 次"},
					{5, "5 次"},
				}
				cds.SegmentedTrack(c, pal, func() {
					for _, r := range responders {
						c.Key("resp-opt:" + strconv.Itoa(r.val))
						if cds.SegmentedOption(c, pal, r.label, g.maxResponders == r.val, busy).Grow(1).MinWidth(0).Clicked() {
							g.maxResponders = r.val
						}
					}
				}).FillWidth()
			})

			ui.Column(c).FillWidth().Gap(2).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Text(c, "自动接力上限").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
					if activeMode == group.RoutingMentionOnly {
						ui.Text(c, "仅 @直达不接力").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
					}
				})
				relayDisabled := busy || activeMode == group.RoutingMentionOnly
				type relayOpt struct {
					val, label string
				}
				relays := []relayOpt{
					{"1", "不接力"},
					{"2", "2 轮"},
					{"3", "3 轮"},
					{"", "6 轮（默认）"},
				}
				curRelay := strings.TrimSpace(g.relayLimit)
				if curRelay == "6" {
					curRelay = ""
				}
				cds.SegmentedTrack(c, pal, func() {
					for _, r := range relays {
						c.Key("relay-opt:" + r.val)
						if cds.SegmentedOption(c, pal, r.label, curRelay == r.val, relayDisabled).Clicked() {
							g.relayLimit = r.val
						}
					}
				})
			})
		})
	}

	renderWindowPicker := func() {
		ui.Column(c).FillWidth().Gap(2).Children(func() {
			ui.Text(c, "共享上下文窗口").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
			type winOpt struct {
				val   int
				label string
			}
			windows := []winOpt{
				{6, "6 条"},
				{0, "12 条（默认）"},
				{24, "24 条"},
				{48, "48 条"},
			}
			curWin := g.recentWindow
			if curWin == group.DefaultRecentMsgs {
				curWin = 0
			}
			cds.SegmentedTrack(c, pal, func() {
				for _, w := range windows {
					c.Key("win-opt:" + strconv.Itoa(w.val))
					if cds.SegmentedOption(c, pal, w.label, curWin == w.val, busy).Clicked() {
						g.recentWindow = w.val
					}
				}
			})
		})
	}

	renderWorkingDirAndBudget := func() {
		ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {

			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Text(c, "工作目录").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
					ui.Row(c).AlignItems(ui.Center).Gap(2).Children(func() {
						if a.deps.PickProjectDir != nil && !busy {
							if a.miniIconAction(c, pal, "folder", "选择群组工作目录", false).Clicked() {
								pick := a.deps.PickProjectDir
								go func() {
									dir, err := pick()
									a.postBotUI(func() {
										if err == nil && strings.TrimSpace(dir) != "" {
											a.bot.groups.workingDir = strings.TrimSpace(dir)
										}
									})
								}()
							}
						}
						if strings.TrimSpace(g.workingDir) != "" && !busy {
							if a.miniIconAction(c, pal, "x", "恢复跟随主理目录", false).Clicked() {
								g.workingDir = ""
							}
						}
					})
				})
				ui.TextInput(c, &g.workingDir).Label("群组工作目录").Placeholder("留空则跟随主理包子工作区").FillWidth()
			})

			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Text(c, "单轮词元预算").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
				type budgetOpt struct {
					val   int
					label string
				}
				budgets := []budgetOpt{
					{16000, "1.6 万"},
					{0, "3.2 万（默认）"},
					{64000, "6.4 万"},
					{128000, "12.8 万"},
				}
				curBudget := g.maxTurnTokens
				if curBudget == group.DefaultTurnBudget {
					curBudget = 0
				}
				cds.SegmentedTrack(c, pal, func() {
					for _, b := range budgets {
						c.Key("budget-opt:" + strconv.Itoa(b.val))
						if cds.SegmentedOption(c, pal, b.label, curBudget == b.val, busy).Clicked() {
							g.maxTurnTokens = b.val
						}
					}
				})
			})
		})
	}

	renderMaintenance := func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "聊天记录维护").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
				ui.Text(c, "清空消息但保留成员与配置").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
			})
			if !g.clearConfirm {
				if cds.IconButtonSized(c, pal, "trash", "清空记录", cds.ButtonHeightXS, false).Disabled(busy).Clicked() {
					g.clearConfirm = true
				}
			} else {
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(4).Children(func() {
					if cds.ButtonSized(c, pal, "取消", cds.ButtonGhost, cds.ButtonXS).Clicked() {
						g.clearConfirm = false
					}
					if cds.ButtonSized(c, pal, "确认清空", cds.ButtonGhostDanger, cds.ButtonXS).Disabled(busy).Clicked() {
						a.clearBotGroupHistory(g.editingID)
					}
				})
			}
		})
	}

	if g.editingID == "" {
		renderNameAndMembers(false)
		cds.Divider(c, pal)
		renderDrawerDisclosure(c, pal, "group-create-more", "群组上下文与协作策略", "可选", &g.advancedOpen, nil, func() {
			ui.Column(c).FillWidth().Gap(cds.Space2).Padding(cds.Space1, 0, 0, 0).Children(func() {
				renderContextInputs()
				cds.Divider(c, pal)
				renderRoutingSection()
				renderWindowPicker()
			})
		})
		return
	}

	ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
		renderNameAndMembers(true)
		cds.Divider(c, pal)
		renderDrawerDisclosure(c, pal, "group-routing", "协作", routingModeShortLabel(g.routingMode), &g.advancedOpen, nil, func() {
			renderRoutingSection()
			renderWorkingDirAndBudget()
		})
		renderDrawerDisclosure(c, pal, "group-context", "上下文", "", &g.contextOpen, nil, func() {
			renderContextInputs()
			renderWindowPicker()
		})
		cds.Divider(c, pal)
		renderMaintenance()
	})

	if busy {
		ui.Text(c, "回复完成后可保存成员或配置更改").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
	}
}

func (a *App) renderBotGroupFormFooter(c *ui.Context, pal cds.Palette, submit string) {
	g := &a.bot.groups
	busy := g.editingID != "" && a.groupBusy(g.editingID)
	dirty := a.botGroupFormDirty()
	ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
		if dirty {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(4).Children(func() {
				_ = ui.Box(c).Size(6, 6).Radius(3).Background(pal.Warning)
				ui.Text(c, "有未保存更改").FontSize(cds.TextMicro).TextColor(pal.Warning)
			})
		}
		ui.Row(c).FillWidth().Shrink(0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			if g.editingID != "" {
				if cds.IconAction(c, pal, "trash", "删除群组", cds.ButtonGhostDanger, cds.ButtonSM).Disabled(busy).Clicked() {
					g.deleteID = g.editingID
				}
			} else {
				ui.Box(c).Size(1, 1)
			}
			ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
				if g.createOpen {
					if cds.IconAction(c, pal, "close", "取消", cds.ButtonGhost, cds.ButtonSM).Clicked() {
						g.createOpen = false
					}
				} else if dirty && g.editingID != "" {
					if cds.IconAction(c, pal, "rotate-ccw", "重置", cds.ButtonGhost, cds.ButtonSM).Disabled(busy).Clicked() {
						if room, ok := a.activeBotGroupRoom(); ok {
							a.syncBotGroupForm(room)
						}
					}
				}
				canSave := !busy && strings.TrimSpace(g.name) != "" && g.admin != "" && g.selected[g.admin]
				submitIcon := "save"
				if g.editingID == "" {
					submitIcon = "check"
				}
				if cds.IconAction(c, pal, submitIcon, submit, cds.ButtonPrimary, cds.ButtonSM).Disabled(!canSave).Clicked() {
					a.submitBotGroup()
				}
			})
		})
	})
}

func botGroupThreadHasUsage(th *botGroupThread) bool {
	if th == nil {
		return false
	}
	return th.stats.Used > 0 || th.stats.TurnTokens > 0 || th.stats.InputTokens > 0 || th.stats.CacheReadTokens > 0 || th.stats.CacheWriteTokens > 0 ||
		th.liveInput > 0 || th.liveCacheRead > 0 || th.liveCacheWrite > 0
}

func (a *App) botGroupAvatar(c *ui.Context, pal cds.Palette, slug string) {
	for _, bz := range a.bot.baozis {
		if bz.Spec.Slug == slug {
			baoziAvatar(c, pal, bz.Spec.Avatar, slug, bz.DisplayName)
			return
		}
	}
	baoziAvatar(c, pal, tangma.BaoziAvatar{}, slug, slug)
}

func (a *App) botGroupTopbar(c *ui.Context, pal cds.Palette, room group.Group) {
	th := a.bot.groups.threads[room.ID]
	if th == nil {
		return
	}
	if th.stats.Window <= 0 {
		th.stats.Window = a.resolveGroupContextWindow(room.ID)
	}
	if th.stats.Used == 0 && len(th.messages) > 0 {
		th.stats.Used = estimateGroupMessages(th.messages, th.stats.Window)
	}
	th.stats.HasContextData = th.stats.Window > 0
	if botGroupThreadHasUsage(th) {
		stats := th.stats
		stats.InputTokens += th.liveInput
		stats.CacheReadTokens += th.liveCacheRead
		stats.CacheWriteTokens += th.liveCacheWrite
		stats.LastInputTokens = th.turnInput + th.liveInput
		stats.LastCacheReadTokens = th.turnCacheRead + th.liveCacheRead
		stats.LastCacheWriteTokens = th.turnCacheWrite + th.liveCacheWrite
		stats.HasLastCacheData = stats.LastInputTokens+stats.LastCacheReadTokens+stats.LastCacheWriteTokens > 0
		stats.HasCacheData = stats.InputTokens+stats.CacheReadTokens+stats.CacheWriteTokens > 0
		stats.AutoCompactThreshold = a.autoCompactThreshold()
		c.Key("topbar-stats:group:" + room.ID)
		cds.TopbarStatsBar(c, pal, stats, a.topbarToggles())
	}
	if speaker := a.deps.Groups.ActiveSpeaker(room.ID); speaker != "" {
		cds.ThinkingWave(c, pal, pal.Brand)
		ui.Text(c, a.groupMemberName(speaker)+" 发言中").MaxWidth(120).SingleLine().FontSize(cds.TextCaption).TextColor(pal.TextSecondary)
	}
	if cds.IconButton(c, pal, "members", "群组设置", a.bot.drawer == botDrawerGroup).Clicked() {
		if a.bot.drawer == botDrawerGroup {
			a.closeBotDrawer()
		} else {
			a.editBotGroup(room)
		}
	}
	a.botWorkspaceTools(c, pal)
}

// InputTokens in the group journal includes cached input. Old records have
// totals but no provider cache breakdown.
func (th *botGroupThread) recordUsage(msg group.GroupMessage) {
	if msg.Role == "user" {
		th.reportedTurnTokens = 0
		th.turnInput, th.turnCacheRead, th.turnCacheWrite = 0, 0, 0
		th.liveInput, th.liveCacheRead, th.liveCacheWrite = 0, 0, 0
		return
	}
	if msg.Role != "assistant" {
		return
	}
	th.liveInput, th.liveCacheRead, th.liveCacheWrite = 0, 0, 0
	th.reportedTurnTokens += msg.InputTokens + msg.OutputTokens
	if th.reportedTurnTokens > 0 {
		th.stats.TurnTokens, th.stats.HasUsageData = th.reportedTurnTokens, true
	}
	if u := msg.Usage; u != nil {
		uncached := u.MeasuredMisses(msg.InputTokens)
		th.stats.InputTokens += uncached
		th.stats.CacheReadTokens += u.CacheRead
		th.stats.CacheWriteTokens += u.CacheWrite
		th.stats.HasCacheData = th.stats.InputTokens+th.stats.CacheReadTokens+th.stats.CacheWriteTokens > 0
		th.turnInput += uncached
		th.turnCacheRead += u.CacheRead
		th.turnCacheWrite += u.CacheWrite
		th.stats.Used = u.ContextUsed
		if u.ContextWindow > 0 {
			th.stats.Window = u.ContextWindow
		}
		th.stats.HasContextData = th.stats.Window > 0
	}
}

func (a *App) stopAllBotGroup(id string) {
	if th := a.bot.groups.threads[id]; th != nil && th.cancel != nil {
		th.stopping = true
		th.cancel()
	}
	a.deps.Groups.StopAll(id)
}

func (a *App) skipBotGroupSpeaker(id string) {
	if a.deps.Groups != nil && a.deps.Groups.SkipCurrentSpeaker(id) {
		a.Notify("已跳过当前发言，继续下一位成员")
	}
}

func (a *App) groupMemberSupportsImages(slug string) bool {
	for _, bz := range a.bot.baozis {
		if bz.Spec.Slug == slug {
			id, model := a.botRunModel(bz.Spec)
			return configuredModelSupportsImages(a.bot.providers, id, model)
		}
	}
	return false
}

func (a *App) sendBotGroup(room group.Group, th *botGroupThread, text string) bool {
	body, quotes := text, th.quotes
	text = quotes.message(strings.TrimSpace(text))
	if strings.TrimSpace(text) == "" && len(th.attachments.Files) == 0 {
		return false
	}
	nativeImages := true
	visionFallback := false
	if len(th.attachments.Files) > 0 {
		names := make(map[string]string, len(room.Members))
		for _, slug := range room.Members {
			names[slug] = a.groupMemberName(slug)
		}
		targets := group.ParseMentions(body, room.Members, names, "")
		if len(targets) == 0 {
			activeSpeaker := ""
			if a.deps.Groups != nil {
				activeSpeaker = strings.TrimSpace(a.deps.Groups.ActiveSpeaker(room.ID))
			}
			switch {
			case activeSpeaker != "":
				targets = []string{activeSpeaker}
			case room.RoutingMode == group.RoutingAllMembers:
				targets = append([]string(nil), room.Members...)
			case room.AdminID != "":
				targets = []string{room.AdminID}
			case len(room.Members) > 0:
				targets = []string{room.Members[0]}
			}
		}
		hasVision := a.hasConfiguredVisionModel()
		anyNative := false
		allNative := len(targets) > 0
		allSupported := true
		for _, slug := range targets {
			if a.groupMemberSupportsImages(slug) {
				anyNative = true
			} else {
				allNative = false
				if !hasVision {
					allSupported = false
				}
			}
		}
		switch {
		case !allSupported:
			nativeImages = false
			visionFallback = false
		case allNative:
			nativeImages = true
			visionFallback = hasVision
		case anyNative:
			// Heterogeneous group: vision-capable targets get native Images,
			// text-only targets strip raw Images in tangma/turn.go and call inspect_image.
			nativeImages = true
			visionFallback = true
		default:
			// All initial targets are text-only and Vision Model is configured:
			// omit raw base64 Images and surface attachment paths for inspect_image.
			nativeImages = false
			visionFallback = true
		}
	}
	input, err := th.attachments.MessageWithVision(strings.TrimSpace(text), nativeImages, visionFallback)
	if err != nil {
		th.attachments.Error = err.Error()
		return false
	}
	files := th.attachments
	th.attachments = cds.ComposerAttachments{}
	th.draft = ""
	th.quotes = nil
	if th.cancel != nil || a.deps.Groups.IsRunning(room.ID) {
		if steerErr := a.deps.Groups.Steer(room.ID, input); steerErr == nil {
			th.list.ScrollToEnd()
			return true
		} else if !errors.Is(steerErr, group.ErrNotRunning) {
			th.attachments = files
			th.draft = body
			th.quotes = quotes
			a.Notify("群聊插话失败：" + steerErr.Error())
			return false
		}
	}
	prevDone := th.runDone
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	th.runSeq++
	seq := th.runSeq
	th.cancel = cancel
	th.runDone = done
	go func() {
		defer close(done)
		defer cancel()
		if prevDone != nil {
			select {
			case <-prevDone:
			case <-ctx.Done():
				a.postBotUI(func() {
					if th.runSeq == seq {
						th.cancel, th.runDone, th.stopping, th.stream, th.live = nil, nil, false, "", botThread{}
					}
				})
				return
			}
		}
		produced, err := a.deps.Groups.SendInput(ctx, room.ID, input, func(msg group.GroupMessage) {
			a.postBotUI(func() {
				th.messages = append(th.messages, msg)
				th.recordUsage(msg)
				if th.stats.Window <= 0 {
					th.stats.Window = a.resolveGroupContextWindow(room.ID)
				}
				th.stats.HasContextData = th.stats.Window > 0
				if msg.Usage == nil {
					th.stats.Used = estimateGroupMessages(th.messages, th.stats.Window)
				}
				th.restorePlan(msg)
				for _, w := range msg.Widgets {
					if w.Kind == events.WidgetKindADETask {
						a.ensureADECardHydrated(w.TaskID, w.SessionID)
					}
				}
				if msg.Role == "assistant" {
					delete(th.processOpen, "group-live:"+msg.Sender)
					th.live = botThread{}
					th.stream = ""
				}
				th.list.ScrollToEnd()
			})
		}, func(_ string, delta string) {
			a.postBotUI(func() {
				th.stream += delta
				th.list.ScrollToEnd()
			})
		})
		cancelled := ctx.Err() != nil
		a.postBotUI(func() {
			if th.runSeq == seq {
				th.cancel, th.runDone, th.stopping, th.stream, th.live = nil, nil, false, "", botThread{}
			}
			if err != nil && !cancelled {
				if len(produced) == 0 {
					if th.draft == "" {
						th.draft = body
					}
					th.quotes = append(quotes, th.quotes...)
					th.attachments.Files = append(files.Files, th.attachments.Files...)
				}
				a.Notify("群聊发送失败：" + err.Error())
			}
		})
	}()
	return true
}

func (a *App) botGroupMain(c *ui.Context, pal cds.Palette, room group.Group) {
	th := a.bot.groups.threads[room.ID]
	if th == nil {
		return
	}
	ui.Column(c).Fill().MinHeight(0).Children(func() {
		if len(th.plan) > 0 {
			a.renderBotPlanBar(c, pal, th.plan, cds.Space4)
		}
		speaker := a.deps.Groups.ActiveSpeaker(room.ID)
		visibleIdx := make([]int, 0, len(th.messages))
		for idx, msg := range th.messages {
			if msg.Role == "system" && msg.ADEAction == nil && isCompactionSystemText(msg.Content) {
				continue
			}
			visibleIdx = append(visibleIdx, idx)
		}
		a.bot.ade.frameWidgetOwners = computeGroupWidgetOwnership(visibleIdx, th.messages, th.live.streamWidgets)
		defer func() { a.bot.ade.frameWidgetOwners = nil }()
		rows := len(visibleIdx)
		if speaker != "" && !th.stopping {
			rows++
		}
		ui.List(c, &th.list, rows, func(i int) {
			a.bot.ade.frameRowIdx = i
			ui.Box(c).FillWidth().Padding(cds.Space2, a.chatPadX(cds.Space4)).Children(func() {
				a.chatColumn(c, func() {
					if i == len(visibleIdx) {
						a.renderGroupReply(c, pal, room, th, group.GroupMessage{Sender: speaker, Content: th.stream, Reasoning: th.live.streamReasoning, Widgets: th.live.streamWidgets},
							&th.live.thinkingOpen, th.live.streamTools, th.live.liveApprovals, true)
						return
					}
					msg := th.messages[visibleIdx[i]]
					if msg.ADEAction != nil {
						a.renderADEActionNotice(c, pal, *msg.ADEAction)
						return
					}
					switch msg.Role {
					case "user":
						a.userBubbleWithAttachments(c, pal, msg.Content, msg.Attachments)
					case "system":
						ui.Text(c, msg.Content).FontSize(cds.TextCaption).TextColor(pal.TextMuted)
					default:
						open := th.thinking[msg.MsgID]
						if open == nil {
							open = new(bool)
							th.thinking[msg.MsgID] = open
						}
						tools := make([]botToolCall, 0, len(msg.Tools))
						for _, tool := range msg.Tools {
							tools = append(tools, botToolCall{ID: tool.ID, Name: tool.Name, Title: tool.Title,
								Args: compactRawJSON(tool.Arguments), Output: truncateToolOutput(tool.Output), Status: events.ToolStatus(tool.Status)})
						}
						a.renderGroupReply(c, pal, room, th, msg, open, tools, nil, false)
					}
				})
			})
		}).FillWidth().Grow(1).MinHeight(0)

		ui.Column(c).FillWidth().Padding(cds.Space3, a.chatPadX(cds.Space4)).Children(func() {
			a.chatColumn(c, func() {
				a.renderGroupComposer(c, pal, room, th)
			})
		})
	})
}

func (a *App) groupMemberDuplicateName(room group.Group, slug string) bool {
	target := strings.TrimSpace(a.groupMemberName(slug))
	if target == "" {
		return false
	}
	count := 0
	for _, m := range room.Members {
		if strings.TrimSpace(a.groupMemberName(m)) == target {
			count++
			if count > 1 {
				return true
			}
		}
	}
	return false
}

func (a *App) groupMentionToken(room group.Group, slug string) string {
	name := strings.TrimSpace(a.groupMemberName(slug))
	if name == "" || name == slug {
		return slug
	}
	if a.groupMemberDuplicateName(room, slug) {
		return name + "(" + slug + ")"
	}
	return name
}

func (th *botGroupThread) insertMention(prefix, suffix, label string) {
	if prefix != "" {
		last, _ := utf8.DecodeLastRuneInString(prefix)
		if !unicode.IsSpace(last) {
			prefix += " "
		}
	}
	prefix += "@" + label + " "
	th.draft = prefix + suffix
	th.caret = utf8.RuneCountInString(prefix)
	th.focusDraft, th.mentionDismissed = true, true
}

func (a *App) renderGroupComposer(c *ui.Context, pal cds.Palette, room group.Group, th *botGroupThread) {
	c.Key("group-composer:" + room.ID)
	var card ui.Element
	ui.Box(c).FillWidth().Children(func() {
		card = cds.ComposerCard(c, pal, cds.RadiusComposer, func() ui.Element {
		th.quotes.render(c, pal)
		cds.ComposerAttachmentBar(c, pal, &th.attachments)
		input := cds.ComposerInput(c, pal, &th.draft, "给群组发消息…")
		a.focusQuotedDraft(input, &th.draft)
		if th.focusDraft {
			input.Focus().SetTextSelection(th.caret, th.caret)
			th.focusDraft = false
		}
		services := c.Services()
		input.OnPaste(func(string) bool { return th.attachments.AcceptClipboardImage(services, a.sessionStateRoot()) })
		start, end := input.TextSelection()
		runes := []rune(th.draft)
		before, after := string(runes[:min(start, len(runes))]), string(runes[min(end, len(runes)):])
		prefix, options := a.groupMentionCandidates(room, before)
		if th.mentionKey != before {
			th.mentionKey, th.mentionIndex, th.mentionDismissed = before, 0, false
		}
		if th.mentionDismissed || input.Composing() {
			options = nil
		}
		if th.mentionIndex >= len(options) {
			th.mentionIndex = 0
		}
		selectMember := func(slug string) { th.insertMention(prefix, after, a.groupMentionToken(room, slug)); c.Invalidate() }
		input.OnTextKey(func(k ui.TextKey) bool {
			if k.Mods != 0 {
				return false
			}
			choices := options
			lead, tail := prefix, after
			if current := k.Text(); current != string(runes) {
				if !strings.HasSuffix(current, tail) {
					tail = ""
				}
				lead, choices = a.groupMentionCandidates(room, strings.TrimSuffix(current, tail))
				th.mentionIndex = 0
			}
			if len(choices) > 0 {
				switch k.Key {
				case ui.KeyDown, ui.KeyUp:
					step := 1
					if k.Key == ui.KeyUp {
						step = -1
					}
					th.mentionIndex = (th.mentionIndex + step + len(choices)) % len(choices)
					th.revealMention = true
					c.Invalidate()
					return true
				case ui.KeyEnter, ui.KeyTab:
					th.insertMention(lead, tail, a.groupMentionToken(room, choices[th.mentionIndex]))
					next := th.draft
					k.SetText(next)
					pos := th.caret
					if pos <= 0 || pos > utf8.RuneCountInString(next) {
						pos = utf8.RuneCountInString(next)
					}
					k.SetSelection(pos, pos)
					return true
				}
			}
			if k.Key != ui.KeyEnter {
				return false
			}
			if a.sendBotGroup(room, th, k.Text()) {
				k.SetText("")
			}
			return true
		})
		if len(options) > 0 {
			input.OnShortcut(0, ui.KeyEscape, func() { th.mentionDismissed = true; c.Invalidate() })
			open := true
			ui.PopoverBase(c, input, &open, func(panel ui.Element) {
				width := float32(132)
				for _, slug := range options {
					textWidth, _ := c.MeasureText(0, ui.Span{Text: a.groupMemberName(slug), Size: cds.TextCaption, Font: cds.FontSans})
					rowWidth := textWidth + 62 // avatar, gap, and panel padding
					if slug == room.AdminID {
						rowWidth += 32
					}
					width = max(width, rowWidth)
					if width >= 220 {
						break
					}
				}
				width = min(width, 220, max(96, a.botMainWidth(c)-2*cds.Space4))
				panel.AttachTo(input, ui.AnchorTopStart, ui.AnchorBottomStart).Margin(6, 0).Width(width).Padding(4).Radius(cds.RadiusPanel).Background(pal.Surface3).Border(1, pal.BorderStrong).Shadow(0, 5, 18, 0, pal.ShadowLG)
				ui.Scroll(c).FillWidth().Height(float32(min(len(options), 4)) * 32).Label("@提及群成员").Children(func() {
					for idx, slug := range options {
						c.Key(slug)
						btn := ui.ButtonBase(c).FillWidth().Height(32).Shrink(0).Padding(0, cds.Space2).Radius(cds.RadiusBtnSM).AlignItems(ui.Center).Justify(ui.Start).Gap(cds.Space2).Label("@" + a.groupMemberName(slug)).Tooltip("@" + slug).KeepFocus()
						if idx == th.mentionIndex {
							btn.Background(pal.BrandSubtle)
							if th.revealMention {
								btn.ScrollIntoView()
								th.revealMention = false
							}
						} else if btn.Hovered() {
							btn.Background(pal.SurfaceHover)
						}
						btn.Children(func() {
							a.botGroupAvatar(c, pal, slug)
							ui.Text(c, a.groupMemberName(slug)).MinWidth(0).Shrink(1).FontSize(cds.TextCaption).TextColor(pal.TextPrimary).SingleLine()
							if a.groupMemberDuplicateName(room, slug) {
								ui.Text(c, "@"+slug).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
							}
							if slug == room.AdminID {
								ui.Spacer(c)
								ui.Text(c, "主理").FontSize(cds.TextMicro).TextColor(pal.TextSecondary)
							}
						})
						if btn.Clicked() {
							selectMember(slug)
						}
					}
				})
			})
			if !open {
				th.mentionDismissed = true
			}
		}
		cds.ComposerFooter(c, pal, func() {
			cds.ComposerPickAttachment(c, pal, &th.attachments, a.deps.PickFiles)
			if cds.IconButton(c, pal, "mention", "提及成员", len(options) > 0).KeepFocus().Clicked() {
				if len(options) > 0 {
					th.mentionDismissed = true
					input.Focus()
				} else if _, existing := a.groupMentionCandidates(room, before); len(existing) > 0 {
					th.mentionDismissed = false
					input.Focus()
				} else {
					lead := before
					if lead != "" {
						prev, _ := utf8.DecodeLastRuneInString(lead)
						if !unicode.IsSpace(prev) {
							lead += " "
						}
					}
					lead += "@"
					th.draft, th.caret, th.focusDraft = lead+after, utf8.RuneCountInString(lead), true
				}
				c.Invalidate()
			}
		}, func() {
			canSend := !input.Composing() && (strings.TrimSpace(th.draft) != "" || len(th.quotes) > 0 || len(th.attachments.Files) > 0)
			if th.cancel != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
					if cds.IconButton(c, pal, "skip-forward", "跳过当前发言", false).Disabled(th.stopping).Clicked() {
						a.skipBotGroupSpeaker(room.ID)
					}
					if cds.IconButton(c, pal, "stop", "停止全群", true).Disabled(th.stopping).Clicked() {
						a.stopAllBotGroup(room.ID)
					}
					cds.ComposerActions(c, pal, false, canSend, func() { a.sendBotGroup(room, th, th.draft) }, nil)
				})
			} else {
				cds.ComposerActions(c, pal, false, canSend, func() { a.sendBotGroup(room, th, th.draft) }, nil)
			}
		})
		return input
		})
		a.renderBotComposerADEEntry(c, pal, room.ID, true)
	})
	th.attachments.AcceptDrop(card)
}

func (a *App) groupMentionCandidates(room group.Group, draft string) (string, []string) {
	i := strings.LastIndexByte(draft, '@')
	if i < 0 {
		return "", nil
	}
	rawFilter := draft[i+1:]
	if i > 0 {
		prev, _ := utf8.DecodeLastRuneInString(draft[:i])
		if (prev < utf8.RuneSelf && unicode.IsLetter(prev)) || unicode.IsNumber(prev) || prev == '_' {
			return "", nil
		}
	}
	filter := strings.ToLower(rawFilter)
	hasSpace := strings.IndexFunc(rawFilter, unicode.IsSpace) >= 0
	var options []string
	for _, slug := range room.Members {
		nameLower := strings.ToLower(strings.TrimSpace(a.groupMemberName(slug)))
		if hasSpace {
			if strings.HasPrefix(nameLower, filter) {
				options = append(options, slug)
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(slug), filter) || strings.Contains(nameLower, filter) {
			options = append(options, slug)
		}
	}
	if len(options) == 0 {
		return "", nil
	}
	return draft[:i], options
}

func (a *App) renderGroupReply(c *ui.Context, pal cds.Palette, room group.Group, th *botGroupThread, msg group.GroupMessage, open *bool, tools []botToolCall, approvals []botApprovalItem, live bool) {
	senderName := a.groupMemberName(msg.Sender)
	attachMenu := func(el ui.Element) {
		el.ContextMenu(func(m *ui.Menu) {
			if m.Item("提及这位成员").Chosen() {
				if th := a.bot.groups.threads[room.ID]; th != nil {
					th.insertMention(th.draft, "", a.groupMentionToken(room, msg.Sender))
				}
			}
			if m.Item("复制成员标识").Chosen() {
				c.WriteClipboard("@" + msg.Sender)
			}
			if strings.TrimSpace(msg.Content) != "" {
				a.messageMenu(c, m, msg.Content)
			}
		})
	}

	reasoning := cds.TrimMarkdown(msg.Reasoning)
	prose := cds.TrimMarkdown(msg.Content)

	ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(cds.Space3).Children(func() {
		// Left gutter: 28px Sugar Bot mascot avatar with live state
		avatarState := BaoziStateIdle
		if live {
			avatarState = BaoziStateWorking
			for _, ap := range approvals {
				if ap.State == cds.ApprovalPending {
					avatarState = BaoziStateConfused
					break
				}
			}
			if avatarState == BaoziStateWorking {
				for i := len(tools) - 1; i >= 0; i-- {
					if tools[i].Status == events.ToolStatusRunning || tools[i].Status == events.ToolStatusPending {
						if isSearchingToolName(tools[i].Name) {
							avatarState = BaoziStateSearching
						}
						break
					}
				}
			}
			if avatarState == BaoziStateWorking && reasoning != "" && prose == "" && len(tools) == 0 {
				avatarState = BaoziStateThinking
			}
		} else {
			switch normalizeStopKind(msg.StopReason) {
			case "error":
				avatarState = BaoziStateFailed
			case "aborted", "length":
				avatarState = BaoziStateConfused
			}
		}
		avatarGutter := ui.Box(c).Shrink(0).Margin(2, 0, 0, 0).Children(func() {
			var av tangma.BaoziAvatar
			for _, bz := range a.bot.baozis {
				if bz.Spec.Slug == msg.Sender {
					av = bz.Spec.Avatar
					break
				}
			}
			baoziAvatarStateSized(c, pal, av, avatarState, msg.Sender, senderName, 28)
		})
		attachMenu(avatarGutter)

		col := ui.Column(c).Grow(1).MinWidth(0).Gap(cds.Space1)
		col.Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
				ui.Text(c, senderName).FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary).SingleLine()
				if msg.Sender == room.AdminID {
					cds.Badge(c, pal, "主理", cds.ToneBrand)
				}
			})
			thinkingCount := 0
			if reasoning != "" {
				thinkingCount = 1
			}
			if a.bot.showProcess && (thinkingCount > 0 || len(tools) > 0) {
				groupKey := msg.MsgID
				if groupKey == "" {
					groupKey = "group-live:" + msg.Sender
				}
				var overrides map[string]bool
				if th != nil {
					overrides = th.processOpen
				}
				procOpen := resolveProcessOpen(overrides, groupKey, live)
				wasOpen := procOpen
				cds.TurnProcess(c, pal, &procOpen, thinkingCount, len(tools), live, func() {
					var items []cds.ProcessItem
					if reasoning != "" {
						items = append(items, cds.ProcessItem{Kind: cds.ProcessThinking, Text: reasoning})
					}
					for i := range tools {
						items = append(items, cds.ProcessItem{Kind: cds.ProcessTool, ToolIndex: i})
					}
					a.renderBotProcessItems(c, pal, groupKey, items, func(item cds.ProcessItem) *botToolCall {
						return &tools[item.ToolIndex]
					}, func(item cds.ProcessItem) {
						a.thinkingBlock(c, pal, open, live, item.Text)
					}, nil)
				})
				if procOpen != wasOpen && th != nil {
					if th.processOpen == nil {
						th.processOpen = make(map[string]bool)
					}
					th.processOpen[groupKey] = procOpen
				}
			}

			hasVisibleApproval := false
			for _, item := range approvals {
				if !a.bot.showProcess && item.State != cds.ApprovalPending {
					continue
				}
				hasVisibleApproval = true
				c.Key(item.ID)
				cds.ApprovalCard(c, pal, item.Title, item.ToolName, item.ArgsJSON, item.State, func(choice string) {
					if a.deps.Approval != nil {
						if choice == cds.DecisionAllowAlways {
							choice = "always_allow"
						}
						if err := a.deps.Approval.Resolve(item.ID, choice); err != nil {
							a.Notify("提交审批失败：" + err.Error())
						}
					}
				})
			}

			if prose != "" {
				cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
					a.chatMarkdownInBubble(c, pal, prose, live)
				})
			} else if live && !hasVisibleApproval && len(msg.Widgets) == 0 {
				if !a.bot.showProcess {
					cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
						a.renderStreamingIndicator(c, pal, "正在输入…")
					})
				} else if reasoning == "" && len(tools) == 0 {
					cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
						a.renderStreamingIndicator(c, pal, "正在生成回复...")
					})
				}
			}

			// Live ADE status cards are never hidden or folded by bot.showProcess == false.
			if len(msg.Widgets) > 0 {
				a.renderInlineADEWidgets(c, pal, room.ID, true, msg.Widgets, a.bot.ade.frameRowIdx, a.bot.ade.frameWidgetOwners, func(ownerRow int) {
					if th != nil {
						th.list.ScrollIntoView(ownerRow)
					}
				})
			}

			hasStopBadge := normalizeStopKind(msg.StopReason) != ""
			if !live && (prose != "" || len(msg.Mentions) > 0 || hasStopBadge) {
				if len(msg.Mentions) == 0 {
					copyText := ""
					if prose != "" {
						copyText = msg.Content
					}
					a.renderTurnFooter(c, pal, msg.StopReason, false, copyText, false, nil, nil, nil)
				} else {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(cds.Space1).Children(func() {
						for _, slug := range msg.Mentions {
							cds.Badge(c, pal, "委派 @"+a.groupMemberName(slug), cds.ToneNeutral)
						}
						switch normalizeStopKind(msg.StopReason) {
						case "aborted":
							cds.Badge(c, pal, "已停止", cds.ToneWarning)
						case "length":
							cds.Badge(c, pal, "达到长度上限", cds.ToneWarning)
						case "error":
							cds.Badge(c, pal, "执行异常", cds.ToneDanger)
						}
						if prose != "" {
							if a.miniIconAction(c, pal, "copy", "复制回复", false).Clicked() {
								c.WriteClipboard(msg.Content)
								a.Notify("已复制到剪贴板")
							}
						}
					})
				}
			}
		})
		attachMenu(col)
	})
}

func (th *botGroupThread) restorePlan(msg group.GroupMessage) {
	if msg.Role == "user" {
		th.plan = nil
	}
	for _, tool := range msg.Tools {
		if tool.Name == "todo" && json.Valid([]byte(tool.Output)) && strings.HasPrefix(strings.TrimSpace(tool.Output), "[") {
			th.plan = parsePlanEntries([]byte(tool.Output))
		}
	}
}

func (a *App) onBotGroupEvent(ev events.Event) bool {
	id, ok := strings.CutPrefix(ev.SessionID, "group:")
	if !ok {
		return false
	}
	th := a.bot.groups.threads[id]
	if th == nil {
		return true
	}
	switch p := ev.Payload.(type) {
	case events.PlanUpdated:
		th.plan = parsePlanEntries(p.Entries)
	case events.ContextEstimated:
		th.stats.Used = p.Tokens
		if p.Window > 0 {
			th.stats.Window = p.Window
		} else if th.stats.Window <= 0 {
			th.stats.Window = a.resolveGroupContextWindow(id)
		}
		th.stats.HasContextData = th.stats.Window > 0
	case events.UsageUpdated:
		in := max(0, p.InputTokens)
		out := max(0, p.OutputTokens)
		cr := max(0, p.CacheReadTokens)
		cw := max(0, p.CacheWriteTokens)
		th.liveInput = max(0, in-p.UnreportedInput)
		th.liveCacheRead = cr
		th.liveCacheWrite = cw
		if total := in + out + cr + cw; total > 0 {
			th.stats.TurnTokens, th.stats.HasUsageData = th.reportedTurnTokens+total, true
		}
		if p.ContextUsed != nil {
			th.stats.Used = *p.ContextUsed
		}
		if p.ContextWindow != nil && *p.ContextWindow > 0 {
			th.stats.Window = *p.ContextWindow
		} else if th.stats.Window <= 0 {
			th.stats.Window = a.resolveGroupContextWindow(id)
		}
		th.stats.HasContextData = th.stats.Window > 0
	case events.ReasoningDelta:
		th.live.streamReasoning += p.Text
	case events.ToolStarted:
		upsertToolCall(&th.live.streamTools, botToolCall{ID: p.ToolCallID, Name: p.ToolName, Title: p.Title, Status: p.Status, Args: compactRawJSON(p.Arguments)})
	case events.ToolFinished:
		upsertToolCall(&th.live.streamTools, botToolCall{ID: p.ToolCallID, Name: p.ToolName, Status: p.Status, Output: p.Output})
	case events.ApprovalRequested:
		upsertApprovalItem(&th.live.liveApprovals, botApprovalItem{ID: p.ApprovalID, Title: p.Title, ToolName: p.ToolName,
			ArgsJSON: formatApprovalArgs(p), State: cds.ApprovalPending})
	case events.ApprovalResolved:
		updateApprovalState(&th.live, p.ApprovalID, mapApprovalResolution(p.Status, p.Decision))
	case events.WidgetAttached:
		if p.Widget.Kind == events.WidgetKindADETask && strings.TrimSpace(p.Widget.TaskID) != "" {
			appendUniqueWidget(&th.live.streamWidgets, p.Widget)
			a.ensureADECardHydrated(p.Widget.TaskID, p.Widget.SessionID)
			th.list.ScrollToEnd()
		}
	}
	return true
}
