package nativeui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
)

const codeSplitLayoutsSettingKey = "native.ui.codeSplitLayouts"

type splitAxis uint8

const (
	splitNone splitAxis = iota
	splitHorizontal
	splitVertical
)

const maxWorkspaceSplitLeaves = 6

type workspacePaneNode struct {
	ID          string
	Axis        splitAxis
	Ratio       float32
	First       *workspacePaneNode
	Second      *workspacePaneNode
	TabIDs      []string
	ActiveTabID string
}

type persistedSplitNode struct {
	ID          string              `json:"id"`
	Axis        splitAxis           `json:"axis,omitempty"`
	Ratio       float32             `json:"ratio,omitempty"`
	First       *persistedSplitNode `json:"first,omitempty"`
	Second      *persistedSplitNode `json:"second,omitempty"`
	TabIDs      []string            `json:"tabs,omitempty"`
	ActiveTabID string              `json:"active,omitempty"`
}

type persistedTaskSplitLayout struct {
	ActivePaneID string              `json:"activePane,omitempty"`
	ZoomedPaneID string              `json:"zoomedPane,omitempty"`
	Root         *persistedSplitNode `json:"root,omitempty"`
}

func serializeSplitNode(n *workspacePaneNode) *persistedSplitNode {
	if n == nil {
		return nil
	}
	return &persistedSplitNode{
		ID:          n.ID,
		Axis:        n.Axis,
		Ratio:       n.Ratio,
		First:       serializeSplitNode(n.First),
		Second:      serializeSplitNode(n.Second),
		TabIDs:      append([]string(nil), n.TabIDs...),
		ActiveTabID: n.ActiveTabID,
	}
}

func deserializeSplitNode(p *persistedSplitNode, maxSeq *uint64) *workspacePaneNode {
	if p == nil {
		return nil
	}
	if strings.HasPrefix(p.ID, "p") {
		if n, err := strconv.ParseUint(strings.TrimPrefix(p.ID, "p"), 10, 64); err == nil && n > *maxSeq {
			*maxSeq = n
		}
	}
	return &workspacePaneNode{
		ID:          p.ID,
		Axis:        p.Axis,
		Ratio:       p.Ratio,
		First:       deserializeSplitNode(p.First, maxSeq),
		Second:      deserializeSplitNode(p.Second, maxSeq),
		TabIDs:      append([]string(nil), p.TabIDs...),
		ActiveTabID: p.ActiveTabID,
	}
}

func (a *App) loadPersistedSplitLayouts() map[string]persistedTaskSplitLayout {
	if a.code.splitLayoutsLoaded {
		return a.code.splitLayouts
	}
	a.code.splitLayoutsLoaded = true
	a.code.splitLayouts = make(map[string]persistedTaskSplitLayout)
	if a.code.splitLayoutJSON == nil {
		a.code.splitLayoutJSON = make(map[string]string)
	}
	if a.deps.LoadSettings == nil {
		return a.code.splitLayouts
	}
	cfg, err := a.deps.LoadSettings()
	if err != nil {
		return a.code.splitLayouts
	}
	raw, ok := cfg[codeSplitLayoutsSettingKey]
	if !ok || raw == nil {
		return a.code.splitLayouts
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return a.code.splitLayouts
	}
	var parsed map[string]persistedTaskSplitLayout
	if err := json.Unmarshal(data, &parsed); err == nil {
		for k, v := range parsed {
			a.code.splitLayouts[k] = v
			if b, err := json.Marshal(v); err == nil {
				a.code.splitLayoutJSON[k] = string(b)
			}
		}
	}
	return a.code.splitLayouts
}

func (a *App) restoreSplitLayout(task *codeTask) {
	if task == nil || task.splitLoaded {
		return
	}
	task.splitLoaded = true
	if task.paneRoot != nil {
		return
	}
	layouts := a.loadPersistedSplitLayouts()
	saved, ok := layouts[task.ID]
	if !ok || saved.Root == nil {
		return
	}
	var maxSeq uint64
	task.paneRoot = deserializeSplitNode(saved.Root, &maxSeq)
	if maxSeq > task.paneSeq {
		task.paneSeq = maxSeq
	}
	task.activePaneID = saved.ActivePaneID
	task.zoomedPaneID = saved.ZoomedPaneID
	a.reconcilePaneTree(task)
}

func (a *App) saveSplitLayout(task *codeTask) {
	if task == nil || task.ID == "" {
		return
	}
	layouts := a.loadPersistedSplitLayouts()
	if a.code.splitLayoutJSON == nil {
		a.code.splitLayoutJSON = make(map[string]string)
	}
	if paneLeafCount(task.paneRoot) <= 1 && task.zoomedPaneID == "" {
		if _, had := layouts[task.ID]; !had {
			return
		}
		delete(layouts, task.ID)
		delete(a.code.splitLayoutJSON, task.ID)
		if a.deps.SaveSetting != nil {
			_ = a.deps.SaveSetting(codeSplitLayoutsSettingKey, layouts)
		}
		return
	}
	entry := persistedTaskSplitLayout{
		ActivePaneID: task.activePaneID,
		ZoomedPaneID: task.zoomedPaneID,
		Root:         serializeSplitNode(task.paneRoot),
	}
	encoded, err := json.Marshal(entry)
	if err != nil {
		return
	}
	if a.code.splitLayoutJSON[task.ID] == string(encoded) {
		return
	}
	layouts[task.ID] = entry
	a.code.splitLayoutJSON[task.ID] = string(encoded)
	if a.deps.SaveSetting != nil {
		_ = a.deps.SaveSetting(codeSplitLayoutsSettingKey, layouts)
	}
}

func (a *App) isTabVisibleInAnyPane(task *codeTask, tabID string) bool {
	if task == nil || tabID == "" {
		return false
	}
	if task.paneRoot == nil {
		if task.ActiveTermTabID != "" {
			return task.ActiveTermTabID == tabID
		}
		return tabID == task.TabID || tabID == task.ActiveSessionID
	}
	if task.zoomedPaneID != "" {
		if zp := findPaneByID(task.paneRoot, task.zoomedPaneID); zp != nil && zp.isLeaf() {
			return zp.ActiveTabID == tabID
		}
	}
	for _, lf := range collectPaneLeaves(task.paneRoot) {
		if lf.ActiveTabID == tabID {
			return true
		}
	}
	return false
}

func findParentSplitOf(node *workspacePaneNode, paneID string) *workspacePaneNode {
	if node == nil || node.isLeaf() {
		return nil
	}
	if findPaneByID(node.First, paneID) != nil {
		if p := findParentSplitOf(node.First, paneID); p != nil {
			return p
		}
		return node
	}
	if findPaneByID(node.Second, paneID) != nil {
		if p := findParentSplitOf(node.Second, paneID); p != nil {
			return p
		}
		return node
	}
	return nil
}

func (a *App) swapSplitPanes(task *codeTask) {
	if task == nil || paneLeafCount(task.paneRoot) <= 1 {
		return
	}
	parent := findParentSplitOf(task.paneRoot, task.activePaneID)
	if parent == nil {
		parent = task.paneRoot
	}
	if parent == nil || parent.isLeaf() {
		return
	}
	parent.First, parent.Second = parent.Second, parent.First
	a.saveSplitLayout(task)
	a.invalidateCodeUI()
}

func (a *App) toggleSplitAxis(task *codeTask) {
	if task == nil || paneLeafCount(task.paneRoot) <= 1 {
		return
	}
	parent := findParentSplitOf(task.paneRoot, task.activePaneID)
	if parent == nil {
		parent = task.paneRoot
	}
	if parent == nil || parent.isLeaf() {
		return
	}
	if parent.Axis == splitVertical {
		parent.Axis = splitHorizontal
	} else {
		parent.Axis = splitVertical
	}
	a.saveSplitLayout(task)
	a.invalidateCodeUI()
}

func resetSplitRatios(node *workspacePaneNode) {
	if node == nil || node.isLeaf() {
		return
	}
	node.Ratio = 50
	resetSplitRatios(node.First)
	resetSplitRatios(node.Second)
}

func (a *App) equalizeSplitRatios(task *codeTask) {
	if task == nil || paneLeafCount(task.paneRoot) <= 1 {
		return
	}
	resetSplitRatios(task.paneRoot)
	a.saveSplitLayout(task)
	a.invalidateCodeUI()
}

func (a *App) toggleZoomPane(task *codeTask, paneID string) {
	if task == nil || paneLeafCount(task.paneRoot) <= 1 {
		if task != nil && task.zoomedPaneID != "" {
			task.zoomedPaneID = ""
			a.saveSplitLayout(task)
			a.invalidateCodeUI()
		}
		return
	}
	if paneID == "" {
		paneID = task.activePaneID
	}
	if task.zoomedPaneID == paneID {
		task.zoomedPaneID = ""
	} else {
		if lf := findPaneByID(task.paneRoot, paneID); lf != nil && lf.isLeaf() {
			task.zoomedPaneID = lf.ID
			a.focusWorkspacePane(task, lf.ID)
		}
	}
	a.saveSplitLayout(task)
	a.invalidateCodeUI()
}

type workspaceTabDrag struct {
	TaskID       string
	TabID        string
	SourcePaneID string
}

func (n *workspacePaneNode) isLeaf() bool {
	return n != nil && n.Axis == splitNone
}

func (a *App) nextPaneID(task *codeTask) string {
	task.paneSeq++
	return fmt.Sprintf("p%d", task.paneSeq)
}

func (a *App) paneScrollState(paneID string) *ui.ScrollState {
	if a.code.tabBarScrolls == nil {
		a.code.tabBarScrolls = make(map[string]*ui.ScrollState)
	}
	st, ok := a.code.tabBarScrolls[paneID]
	if !ok || st == nil {
		st = &ui.ScrollState{}
		a.code.tabBarScrolls[paneID] = st
	}
	return st
}

func (a *App) taskLiveTabIDs(task *codeTask) ([]string, map[string]bool) {
	if task == nil {
		return nil, nil
	}
	agentTabs := a.workspaceAgentTabs(task)
	termTabs := a.code.termTabsByTask[task.ID]
	ids := make([]string, 0, len(agentTabs)+len(termTabs))
	isTerm := make(map[string]bool, len(agentTabs)+len(termTabs))
	for _, ts := range agentTabs {
		if ts.ID == "" {
			continue
		}
		ids = append(ids, ts.ID)
		isTerm[ts.ID] = false
	}
	for _, tt := range termTabs {
		if tt == nil || tt.ID == "" {
			continue
		}
		ids = append(ids, tt.ID)
		isTerm[tt.ID] = true
	}
	return ids, isTerm
}

func paneLeafCount(node *workspacePaneNode) int {
	if node == nil {
		return 0
	}
	if node.isLeaf() {
		return 1
	}
	return paneLeafCount(node.First) + paneLeafCount(node.Second)
}

func collectPaneLeaves(node *workspacePaneNode) []*workspacePaneNode {
	if node == nil {
		return nil
	}
	if node.isLeaf() {
		return []*workspacePaneNode{node}
	}
	out := collectPaneLeaves(node.First)
	out = append(out, collectPaneLeaves(node.Second)...)
	return out
}

func findPaneByID(node *workspacePaneNode, id string) *workspacePaneNode {
	if node == nil || id == "" {
		return nil
	}
	if node.ID == id {
		return node
	}
	if left := findPaneByID(node.First, id); left != nil {
		return left
	}
	return findPaneByID(node.Second, id)
}

func findPaneOwningTab(node *workspacePaneNode, tabID string) *workspacePaneNode {
	if node == nil || tabID == "" {
		return nil
	}
	if node.isLeaf() {
		if slices.Contains(node.TabIDs, tabID) {
			return node
		}
		return nil
	}
	if left := findPaneOwningTab(node.First, tabID); left != nil {
		return left
	}
	return findPaneOwningTab(node.Second, tabID)
}

func reconcilePaneTabs(node *workspacePaneNode, live map[string]bool, seen map[string]bool) *workspacePaneNode {
	if node == nil {
		return nil
	}
	if node.isLeaf() {
		kept := node.TabIDs[:0]
		for _, id := range node.TabIDs {
			if live[id] && !seen[id] {
				seen[id] = true
				kept = append(kept, id)
			}
		}
		node.TabIDs = kept
		if !slices.Contains(node.TabIDs, node.ActiveTabID) {
			if len(node.TabIDs) > 0 {
				node.ActiveTabID = node.TabIDs[0]
			} else {
				node.ActiveTabID = ""
			}
		}
		return node
	}
	node.First = reconcilePaneTabs(node.First, live, seen)
	node.Second = reconcilePaneTabs(node.Second, live, seen)
	if node.First == nil && node.Second == nil {
		return nil
	}
	if node.First == nil {
		return node.Second
	}
	if node.Second == nil {
		return node.First
	}
	return node
}

func (a *App) reconcilePaneTree(task *codeTask) {
	if task == nil {
		return
	}
	liveIDs, isTerm := a.taskLiveTabIDs(task)
	liveSet := make(map[string]bool, len(liveIDs))
	for _, id := range liveIDs {
		liveSet[id] = true
	}
	seen := make(map[string]bool, len(liveIDs))
	if task.paneRoot != nil {
		task.paneRoot = reconcilePaneTabs(task.paneRoot, liveSet, seen)
	}
	if task.paneRoot == nil {
		id := a.nextPaneID(task)
		task.paneRoot = &workspacePaneNode{
			ID:     id,
			TabIDs: append([]string(nil), liveIDs...),
		}
		for _, tid := range liveIDs {
			seen[tid] = true
		}
		task.activePaneID = id
		if cur := totalActiveTab(task); liveSet[cur] {
			task.paneRoot.ActiveTabID = cur
		} else if len(liveIDs) > 0 {
			task.paneRoot.ActiveTabID = liveIDs[0]
		}
	}

	// Ensure activePaneID points to an existing leaf.
	activePane := findPaneByID(task.paneRoot, task.activePaneID)
	if activePane == nil || !activePane.isLeaf() {
		leaves := collectPaneLeaves(task.paneRoot)
		if len(leaves) > 0 {
			activePane = leaves[0]
			task.activePaneID = activePane.ID
		}
	}

	// Append any newly created tabs not yet assigned to a leaf.
	for _, id := range liveIDs {
		if seen[id] {
			continue
		}
		if activePane != nil {
			activePane.TabIDs = append(activePane.TabIDs, id)
			activePane.ActiveTabID = id
		}
	}

	// Ensure every leaf has a valid ActiveTabID.
	for _, leaf := range collectPaneLeaves(task.paneRoot) {
		if len(leaf.TabIDs) == 0 {
			leaf.ActiveTabID = ""
			continue
		}
		if !slices.Contains(leaf.TabIDs, leaf.ActiveTabID) {
			leaf.ActiveTabID = leaf.TabIDs[0]
		}
	}

	// Synchronize legacy task active fields from activePane.
	if activePane != nil {
		if activePane.ActiveTabID == "" {
			task.ActiveTermTabID = ""
			task.ActiveSessionID = ""
			task.TabID = ""
		} else if isTerm[activePane.ActiveTabID] {
			task.ActiveTermTabID = activePane.ActiveTabID
		} else {
			task.ActiveTermTabID = ""
			task.ActiveSessionID = activePane.ActiveTabID
			task.TabID = activePane.ActiveTabID
			for _, ts := range task.Sessions {
				if ts.ID == activePane.ActiveTabID && ts.EngineID != "" && !isRemovedNativeEngine(ts.EngineID, "") {
					task.EngineID = ts.EngineID
					a.code.selectedEngine = ts.EngineID
					break
				}
			}
		}
	}
}

func (a *App) addTabToPane(task *codeTask, paneID, tabID string) {
	if task == nil || tabID == "" {
		return
	}
	if task.paneRoot == nil {
		a.reconcilePaneTree(task)
	}
	target := findPaneByID(task.paneRoot, paneID)
	if target == nil || !target.isLeaf() {
		target = findPaneByID(task.paneRoot, task.activePaneID)
	}
	if target == nil {
		return
	}
	if owner := findPaneOwningTab(task.paneRoot, tabID); owner != nil && owner != target {
		owner.TabIDs = slices.DeleteFunc(owner.TabIDs, func(id string) bool { return id == tabID })
		if owner.ActiveTabID == tabID {
			owner.ActiveTabID = ""
		}
	}
	if !slices.Contains(target.TabIDs, tabID) {
		target.TabIDs = append(target.TabIDs, tabID)
	}
	target.ActiveTabID = tabID
	task.activePaneID = target.ID
	a.reconcilePaneTree(task)
	a.saveSplitLayout(task)
}

func (a *App) focusWorkspacePane(task *codeTask, paneID string) {
	if task == nil || paneID == "" {
		return
	}
	pane := findPaneByID(task.paneRoot, paneID)
	if pane == nil || !pane.isLeaf() {
		return
	}
	task.activePaneID = pane.ID
	a.reconcilePaneTree(task)
	if task.ActiveTermTabID != "" {
		if tt := a.findWorkspaceTermTab(task.ID, task.ActiveTermTabID); tt != nil {
			tt.focusOnReady = true
			tt.loadingFocus = true
			a.startWorkspaceTermTabInit(tt)
		}
	} else if pane.ActiveTabID != "" {
		a.selectWorkspaceAgentTab(task, pane.ActiveTabID)
	}
	a.invalidateCodeUI()
}

func (a *App) focusAdjacentWorkspacePane(task *codeTask, delta int) {
	if task == nil {
		return
	}
	a.reconcilePaneTree(task)
	leaves := collectPaneLeaves(task.paneRoot)
	if len(leaves) <= 1 {
		return
	}
	curIdx := 0
	for i, lf := range leaves {
		if lf.ID == task.activePaneID {
			curIdx = i
			break
		}
	}
	nextIdx := (curIdx + delta + len(leaves)) % len(leaves)
	a.focusWorkspacePane(task, leaves[nextIdx].ID)
}

func replacePaneNode(root, target, replacement *workspacePaneNode) *workspacePaneNode {
	if root == nil {
		return nil
	}
	if root == target {
		return replacement
	}
	if root.isLeaf() {
		return root
	}
	root.First = replacePaneNode(root.First, target, replacement)
	root.Second = replacePaneNode(root.Second, target, replacement)
	return root
}

func removeLeafAndPromoteSibling(root, target *workspacePaneNode) *workspacePaneNode {
	if root == nil || root == target {
		return nil
	}
	if root.isLeaf() {
		return root
	}
	if root.First == target {
		return root.Second
	}
	if root.Second == target {
		return root.First
	}
	root.First = removeLeafAndPromoteSibling(root.First, target)
	root.Second = removeLeafAndPromoteSibling(root.Second, target)
	return root
}

func findSiblingLeaf(root, target *workspacePaneNode) *workspacePaneNode {
	if root == nil || root.isLeaf() {
		return nil
	}
	if root.First == target {
		leaves := collectPaneLeaves(root.Second)
		if len(leaves) > 0 {
			return leaves[0]
		}
	}
	if root.Second == target {
		leaves := collectPaneLeaves(root.First)
		if len(leaves) > 0 {
			return leaves[len(leaves)-1]
		}
	}
	if s := findSiblingLeaf(root.First, target); s != nil {
		return s
	}
	return findSiblingLeaf(root.Second, target)
}

func (a *App) splitPane(task *codeTask, paneID string, axis splitAxis, newSideFirst bool, tabID string) string {
	if task == nil || axis == splitNone {
		return ""
	}
	a.reconcilePaneTree(task)
	if paneLeafCount(task.paneRoot) >= maxWorkspaceSplitLeaves {
		a.Notify(fmt.Sprintf("最多支持同时打开 %d 个分屏窗格", maxWorkspaceSplitLeaves))
		return ""
	}
	target := findPaneByID(task.paneRoot, paneID)
	if target == nil || !target.isLeaf() {
		target = findPaneByID(task.paneRoot, task.activePaneID)
	}
	if target == nil {
		return ""
	}

	// A split button creates workspace space. Only a tab drag or the
	// explicit "open in split" action transfers a tab.
	var newLeaf *workspacePaneNode
	if tabID != "" {
		src := findPaneOwningTab(task.paneRoot, tabID)
		if src == target && len(target.TabIDs) <= 1 {
			return ""
		}
		if src != nil {
			src.TabIDs = slices.DeleteFunc(src.TabIDs, func(id string) bool { return id == tabID })
			if src.ActiveTabID == tabID {
				if len(src.TabIDs) > 0 {
					src.ActiveTabID = src.TabIDs[0]
				} else {
					src.ActiveTabID = ""
				}
			}
			if src != target && len(src.TabIDs) == 0 && task.paneRoot != src {
				task.paneRoot = removeLeafAndPromoteSibling(task.paneRoot, src)
			}
		}
		target = findPaneByID(task.paneRoot, target.ID)
		if target == nil {
			a.reconcilePaneTree(task)
			return ""
		}
		newLeaf = &workspacePaneNode{
			ID:          a.nextPaneID(task),
			TabIDs:      []string{tabID},
			ActiveTabID: tabID,
		}
	} else {
		newLeaf = &workspacePaneNode{
			ID: a.nextPaneID(task),
		}
	}

	first, second := target, newLeaf
	if newSideFirst {
		first, second = newLeaf, target
	}
	branch := &workspacePaneNode{
		ID:     a.nextPaneID(task),
		Axis:   axis,
		Ratio:  50,
		First:  first,
		Second: second,
	}
	task.zoomedPaneID = ""
	task.paneRoot = replacePaneNode(task.paneRoot, target, branch)
	a.focusWorkspacePane(task, newLeaf.ID)
	a.saveSplitLayout(task)

	return newLeaf.ID
}

func (a *App) moveTabToPane(task *codeTask, tabID, targetPaneID string, insertIdx int) {
	if task == nil || tabID == "" {
		return
	}
	a.reconcilePaneTree(task)
	src := findPaneOwningTab(task.paneRoot, tabID)
	dst := findPaneByID(task.paneRoot, targetPaneID)
	if dst == nil || !dst.isLeaf() {
		return
	}
	if src == dst {
		oldIdx := slices.Index(dst.TabIDs, tabID)
		if oldIdx < 0 {
			return
		}
		dst.TabIDs = slices.Delete(dst.TabIDs, oldIdx, oldIdx+1)
		if insertIdx < 0 || insertIdx > len(dst.TabIDs) {
			insertIdx = len(dst.TabIDs)
		}
		dst.TabIDs = slices.Insert(dst.TabIDs, insertIdx, tabID)
		dst.ActiveTabID = tabID
		a.focusWorkspacePane(task, dst.ID)
		a.saveSplitLayout(task)
		return
	}

	if src != nil {
		src.TabIDs = slices.DeleteFunc(src.TabIDs, func(id string) bool { return id == tabID })
		if src.ActiveTabID == tabID {
			if len(src.TabIDs) > 0 {
				src.ActiveTabID = src.TabIDs[0]
			} else {
				src.ActiveTabID = ""
			}
		}
		if len(src.TabIDs) == 0 && task.paneRoot != src {
			task.paneRoot = removeLeafAndPromoteSibling(task.paneRoot, src)
		}
	}
	dst = findPaneByID(task.paneRoot, targetPaneID)
	if dst == nil {
		a.reconcilePaneTree(task)
		return
	}
	if !slices.Contains(dst.TabIDs, tabID) {
		if insertIdx < 0 || insertIdx > len(dst.TabIDs) {
			dst.TabIDs = append(dst.TabIDs, tabID)
		} else {
			dst.TabIDs = slices.Insert(dst.TabIDs, insertIdx, tabID)
		}
	}
	dst.ActiveTabID = tabID
	if task.zoomedPaneID != "" && findPaneByID(task.paneRoot, task.zoomedPaneID) == nil {
		task.zoomedPaneID = ""
	}
	a.focusWorkspacePane(task, dst.ID)
	a.saveSplitLayout(task)
}

func (a *App) closePane(task *codeTask, paneID string) {
	if task == nil || paneID == "" {
		return
	}
	a.reconcilePaneTree(task)
	target := findPaneByID(task.paneRoot, paneID)
	if target == nil || !target.isLeaf() || task.paneRoot == target {
		return
	}
	sibling := findSiblingLeaf(task.paneRoot, target)
	tabsToClose := append([]string(nil), target.TabIDs...)
	target.TabIDs = nil
	target.ActiveTabID = ""
	if task.zoomedPaneID == target.ID {
		task.zoomedPaneID = ""
	}
	task.paneRoot = removeLeafAndPromoteSibling(task.paneRoot, target)
	if task.zoomedPaneID != "" && paneLeafCount(task.paneRoot) <= 1 {
		task.zoomedPaneID = ""
	}
	for _, tabID := range tabsToClose {
		a.disposeWorkspaceTab(task, tabID)
	}
	if sibling != nil {
		task.activePaneID = sibling.ID
		if sibling.ActiveTabID == "" {
			task.ActiveTermTabID = ""
			task.ActiveSessionID = ""
			task.TabID = ""
		}
		a.focusWorkspacePane(task, sibling.ID)
	} else {
		a.reconcilePaneTree(task)
		a.invalidateCodeUI()
	}
	a.saveSplitLayout(task)
}

func (a *App) mergePaneIntoSibling(task *codeTask, paneID string) {
	if task == nil || paneID == "" {
		return
	}
	a.reconcilePaneTree(task)
	target := findPaneByID(task.paneRoot, paneID)
	if target == nil || !target.isLeaf() || task.paneRoot == target {
		return
	}
	sibling := findSiblingLeaf(task.paneRoot, target)
	if sibling != nil && len(target.TabIDs) > 0 {
		for _, id := range target.TabIDs {
			if !slices.Contains(sibling.TabIDs, id) {
				sibling.TabIDs = append(sibling.TabIDs, id)
			}
		}
		if sibling.ActiveTabID == "" {
			sibling.ActiveTabID = target.TabIDs[0]
		}
	}
	if task.zoomedPaneID == target.ID {
		task.zoomedPaneID = ""
	}
	task.paneRoot = removeLeafAndPromoteSibling(task.paneRoot, target)
	if task.zoomedPaneID != "" && paneLeafCount(task.paneRoot) <= 1 {
		task.zoomedPaneID = ""
	}
	if sibling != nil {
		a.focusWorkspacePane(task, sibling.ID)
	} else {
		a.reconcilePaneTree(task)
		a.invalidateCodeUI()
	}
	a.saveSplitLayout(task)
}

func (a *App) renderWorkspacePaneTree(c *ui.Context, pal cds.Palette, task *codeTask, node *workspacePaneNode, isSplit bool) bool {
	if task == nil || node == nil {
		return false
	}
	if !isSplit && task.zoomedPaneID != "" {
		if zp := findPaneByID(task.paneRoot, task.zoomedPaneID); zp != nil && zp.isLeaf() && paneLeafCount(task.paneRoot) > 1 {
			c.Key("pane-" + zp.ID)
			return a.renderWorkspaceLeafPane(c, pal, task, zp, true)
		}
		task.zoomedPaneID = ""
	}
	if node.isLeaf() {
		c.Key("pane-" + node.ID)
		return a.renderWorkspaceLeafPane(c, pal, task, node, isSplit)
	}
	if node.Ratio <= 0 || node.Ratio >= 100 {
		node.Ratio = 50
	}
	node.Ratio = min(max(node.Ratio, 15), 85)
	prevRatio := node.Ratio
	c.Key("split-" + node.ID)
	dragging := false
	first := func() {
		if a.renderWorkspacePaneTree(c, pal, task, node.First, true) {
			dragging = true
		}
	}
	second := func() {
		if a.renderWorkspacePaneTree(c, pal, task, node.Second, true) {
			dragging = true
		}
	}
	if node.Axis == splitVertical {
		cds.FloatingSplit(c, pal, &node.Ratio, true, first, second)
	} else {
		cds.FloatingSplit(c, pal, &node.Ratio, false, first, second)
	}
	node.Ratio = min(max(node.Ratio, 15), 85)
	if node.Ratio != prevRatio {
		a.saveSplitLayout(task)
	}
	return dragging
}

func (a *App) renderWorkspaceLeafPane(c *ui.Context, pal cds.Palette, task *codeTask, pane *workspacePaneNode, isSplit bool) bool {
	isActivePane := task.activePaneID == pane.ID
	sheet := cds.FloatingSheet(c, pal)
	if isSplit {
		if isActivePane {
			sheet.Border(1.5, pal.Brand.Alpha(0.65)).Shadow(0, 2, 12, 0, pal.ShadowSM)
		} else {
			sheet.Border(1, pal.SheetBorder)
		}
	}

	tabDragging := false
	sheet.Children(func() {
		tabDragging = a.renderWorkspacePaneTabBar(c, pal, task, pane, isSplit, isActivePane)

		bodyBox := ui.Box(c).
			FillWidth().
			Grow(1).
			MinWidth(0).
			MinHeight(0).
			Clip()
		if bodyBox.Pressed() && !isActivePane {
			a.focusWorkspacePane(task, pane.ID)
		}
		bodyBox.Children(func() {
			a.renderPaneBody(c, pal, task, pane, isSplit, isActivePane)
			if isSplit && !isActivePane {
				// Subtle non-blocking contrast wash lets the active pane stand out cleanly.
				ui.Box(c).Absolute().Left(0).Right(0).Top(0).Bottom(0).Background(pal.CanvasBg.Alpha(0.14)).PassThrough()
			}
			if a.code.isDraggingTab {
				a.renderPaneDropZones(c, pal, task, pane)
			}
		})
	})
	return tabDragging
}

func (a *App) renderPaneBody(c *ui.Context, pal cds.Palette, task *codeTask, pane *workspacePaneNode, isSplit, isActivePane bool) {
	activeID := pane.ActiveTabID
	if activeID == "" {
		a.renderPaneEmptyState(c, pal, task, pane, isSplit)
		return
	}
	if tt := a.findWorkspaceTermTab(task.ID, activeID); tt != nil {
		a.startWorkspaceTermTabInit(tt)
		a.renderWorkspaceTerminalTabPane(c, pal, task, tt, isActivePane)
		return
	}
	if sess := a.ensureCodeSession(activeID); sess != nil {
		a.codeConversationPaneForSession(c, pal, task, sess, isActivePane)
		return
	}
	a.renderPaneEmptyState(c, pal, task, pane, isSplit)
}

func (a *App) renderPaneEmptyState(c *ui.Context, pal cds.Palette, task *codeTask, pane *workspacePaneNode, isSplit bool) {
	paneID := ""
	if pane != nil {
		paneID = pane.ID
	}
	ui.Column(c).
		Fill().
		Center().
		Label("空工作区标签启动器").
		Children(func() {
			btn := ui.ButtonBase(c).
				Fill().
				Center().
				Label("打开启动器").
				Tooltip("点击任意处新建标签")
			bg := ui.Transparent
			fg := pal.TextMuted
			if btn.Pressed() {
				bg = pal.SurfacePressed.Alpha(0.35)
				fg = pal.TextPrimary
			} else if btn.Hovered() {
				bg = pal.SurfaceHover.Alpha(0.3)
				fg = pal.TextSecondary
			}
			btn.Background(bg).Children(func() {
				hint := "点击任意处打开启动器"
				if isSplit {
					hint = "点击此处打开或拖入标签"
				}
				ui.Text(c, hint).
					FontSize(cds.TextCaption).
					TextColor(fg).
					SingleLine()
			})
			if btn.Clicked() {
				if paneID != "" {
					a.focusWorkspacePane(task, paneID)
				}
				a.openLauncherForPane(task, paneID)
			}
		})
}

func (a *App) renderPaneDropZones(c *ui.Context, pal cds.Palette, task *codeTask, pane *workspacePaneNode) {
	type zoneSpec struct {
		key          string
		axis         splitAxis
		newSideFirst bool
		isCenter     bool
		setup        func(ui.Element)
	}
	zones := []zoneSpec{
		{
			key: "left", axis: splitHorizontal, newSideFirst: true,
			setup: func(el ui.Element) { el.Left(0).Top(0).Bottom(0).WidthPercent(22) },
		},
		{
			key: "right", axis: splitHorizontal, newSideFirst: false,
			setup: func(el ui.Element) { el.Right(0).Top(0).Bottom(0).WidthPercent(22) },
		},
		{
			key: "top", axis: splitVertical, newSideFirst: true,
			setup: func(el ui.Element) { el.LeftPercent(22).RightPercent(22).Top(0).HeightPercent(24) },
		},
		{
			key: "bottom", axis: splitVertical, newSideFirst: false,
			setup: func(el ui.Element) { el.LeftPercent(22).RightPercent(22).Bottom(0).HeightPercent(24) },
		},
		{
			key: "center", isCenter: true,
			setup: func(el ui.Element) { el.LeftPercent(22).RightPercent(22).TopPercent(24).BottomPercent(24) },
		},
	}

	var hoveredZone string
	for _, z := range zones {
		c.Key("drop-" + pane.ID + "-" + z.key)
		hit := ui.Box(c).Absolute()
		z.setup(hit)
		if drag, ok := ui.DragOver[workspaceTabDrag](hit); ok && drag.TaskID == task.ID && drag.TabID != "" {
			if !z.isCenter || drag.SourcePaneID != pane.ID {
				hoveredZone = z.key
			}
		}
		if drag, ok := ui.Drop[workspaceTabDrag](hit); ok && drag.TaskID == task.ID && drag.TabID != "" {
			if z.isCenter {
				if drag.SourcePaneID != pane.ID {
					a.moveTabToPane(task, drag.TabID, pane.ID, -1)
				}
			} else {
				a.splitPane(task, pane.ID, z.axis, z.newSideFirst, drag.TabID)
			}
			a.code.isDraggingTab = false
			a.code.draggingTab = workspaceTabDrag{}
		}
	}

	if hoveredZone == "" {
		return
	}
	preview := ui.Box(c).Absolute().Radius(8).Background(pal.Brand.Alpha(0.14)).Border(2, pal.Brand)
	switch hoveredZone {
	case "left":
		preview.Left(4).Top(4).Bottom(4).WidthPercent(48)
	case "right":
		preview.Right(4).Top(4).Bottom(4).WidthPercent(48)
	case "top":
		preview.Left(4).Right(4).Top(4).HeightPercent(48)
	case "bottom":
		preview.Left(4).Right(4).Bottom(4).HeightPercent(48)
	case "center":
		preview.Left(4).Right(4).Top(4).Bottom(4)
	}
}

func (a *App) openLauncherForPane(task *codeTask, paneID string) {
	if task == nil {
		return
	}
	if paneID == "" {
		a.reconcilePaneTree(task)
		paneID = task.activePaneID
	}
	a.code.taskModal.open = false
	a.code.launcherTask = task.ID
	a.code.launcherPaneID = paneID
	a.code.launchForm = a.newDefaultLaunchForm(task)
	a.invalidateCodeUI()
}

func (a *App) closeTabLauncher() {
	a.code.launcherTask = ""
	a.code.launcherPaneID = ""
	a.code.launchForm = tabLaunchForm{}
}

func (a *App) newDefaultLaunchForm(task *codeTask) tabLaunchForm {
	engID := ""
	if task != nil && strings.TrimSpace(task.EngineID) != "" && a.hasVisibleEngine(task.EngineID) {
		engID = task.EngineID
	}
	if engID == "" {
		engID = a.preferredInstalledACPEngineID()
	}
	if engID == "" {
		engID = a.pickPreferredVisibleEngine(a.code.engines)
	}
	return tabLaunchForm{
		engine: engID,
		paneID: a.code.launcherPaneID,
	}
}
