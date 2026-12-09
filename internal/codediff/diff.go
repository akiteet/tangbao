package codediff

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// emptyGitTree is Git's well-known SHA-1 empty tree object hash.
const emptyGitTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// ComputeDiff computes a 3-layer trustworthy diff for Git repositories and
// plain non-Git directories without ever mutating the real .git/index.
func ComputeDiff(ctx context.Context, req DiffRequest) (DiffResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.Cwd) == "" {
		return DiffResult{}, fmt.Errorf("cwd required")
	}
	scope := req.Scope
	if scope == "" {
		scope = ScopeWorkingTree
	}

	if scope == ScopeTurnAttributed {
		if req.Turn == nil {
			return DiffResult{}, fmt.Errorf("turn attribution input required for %s", ScopeTurnAttributed)
		}
		return computeTurnAttributedDiff(ctx, req)
	}

	cur, err := CaptureTurnBoundary(ctx, req.Cwd)
	if err != nil {
		return DiffResult{}, err
	}
	if !cur.IsGit {
		var base map[string]PlainFileSnapshot
		if req.PlainBaseline != nil {
			base = req.PlainBaseline.PlainFiles
		}
		files := diffPlainMaps(base, cur.PlainFiles)
		return DiffResult{
			Scope: scope,
			IsGit: false,
			Files: files,
		}, nil
	}

	repoTop, err := gitRepoTop(ctx, req.Cwd)
	if err != nil {
		return DiffResult{}, err
	}

	baseRef := cur.HeadCommit
	if scope == ScopeTaskBaseline && strings.TrimSpace(req.BaseCommit) != "" {
		baseRef = strings.TrimSpace(req.BaseCommit)
	}
	if baseRef == "" {
		baseRef = emptyGitTree
	}

	files, err := diffGitTrees(ctx, repoTop, baseRef, cur.TreeHash)
	if err != nil {
		return DiffResult{}, err
	}
	return DiffResult{
		Scope:   scope,
		IsGit:   true,
		Files:   files,
		BaseRef: baseRef,
		HeadRef: cur.HeadCommit,
	}, nil
}

func computeTurnAttributedDiff(ctx context.Context, req DiffRequest) (DiffResult, error) {
	turn := req.Turn
	cwd := turn.Cwd
	if strings.TrimSpace(cwd) == "" {
		cwd = req.Cwd
	}

	after := turn.After
	if !after.IsGit && after.PlainFiles == nil && after.TreeHash == "" {
		var err error
		after, err = CaptureTurnBoundary(ctx, cwd)
		if err != nil {
			return DiffResult{}, err
		}
	}

	toolSet := normalizeToolPaths(cwd, turn.ToolWritePaths)

	if !after.IsGit || !turn.Before.IsGit {
		allChanges := diffPlainMaps(turn.Before.PlainFiles, after.PlainFiles)
		res := DiffResult{
			Scope: ScopeTurnAttributed,
			IsGit: false,
		}
		for _, fc := range allChanges {
			if isToolWritten(toolSet, fc.Path) {
				fc.Tier = TierToolEvidence
				res.Files = append(res.Files, fc)
			} else {
				fc.Tier = TierUnattributed
				res.UnattributedFiles = append(res.UnattributedFiles, fc)
			}
		}
		if len(res.UnattributedFiles) > 0 || turn.ExternalEditsDetected {
			res.Degraded = true
			res.DegradedReason = "Non-Git directory changes without tool write evidence are listed as unattributed"
		}
		return res, nil
	}

	repoTop, err := gitRepoTop(ctx, cwd)
	if err != nil {
		return DiffResult{}, err
	}

	beforeTree := turn.Before.TreeHash
	if beforeTree == "" {
		beforeTree = emptyGitTree
	}
	afterTree := after.TreeHash
	if afterTree == "" {
		afterTree = emptyGitTree
	}

	allChanges, err := diffGitTrees(ctx, repoTop, beforeTree, afterTree)
	if err != nil {
		return DiffResult{}, err
	}

	changedPaths := make([]string, 0, len(allChanges))
	for _, fc := range allChanges {
		changedPaths = append(changedPaths, fc.Path)
	}

	mergeOnly := upstreamMergeOnlyFiles(ctx, repoTop, turn.Before.HeadCommit, after.HeadCommit, afterTree, changedPaths)

	res := DiffResult{
		Scope:   ScopeTurnAttributed,
		IsGit:   true,
		BaseRef: turn.Before.HeadCommit,
		HeadRef: after.HeadCommit,
	}

	for _, fc := range allChanges {
		if isToolWritten(toolSet, fc.Path) {
			fc.Tier = TierToolEvidence
			res.Files = append(res.Files, fc)
			continue
		}
		if mergeOnly[fc.Path] {
			// File was brought in verbatim by an upstream Git merge; exclude from turn attribution.
			continue
		}
		if turn.IsolatedWorktree && !turn.ExternalEditsDetected {
			fc.Tier = TierBoundaryDiff
			res.Files = append(res.Files, fc)
		} else {
			fc.Tier = TierUnattributed
			res.UnattributedFiles = append(res.UnattributedFiles, fc)
		}
	}

	if len(res.UnattributedFiles) > 0 || turn.ExternalEditsDetected {
		res.Degraded = true
		if turn.ExternalEditsDetected {
			res.DegradedReason = "Concurrent external edits detected; changes outside tool write evidence are listed as unattributed"
		} else {
			res.DegradedReason = "Shared directory changes outside tool write evidence cannot be proven as turn output and are listed as unattributed"
		}
	}

	return res, nil
}

func gitRepoTop(ctx context.Context, cwd string) (string, error) {
	out, err := gitExec(ctx, cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.Clean(filepath.FromSlash(strings.TrimSpace(string(out)))), nil
}

func diffGitTrees(ctx context.Context, repoTop, treeA, treeB string) ([]FileChange, error) {
	if treeA == treeB {
		return nil, nil
	}

	statusOut, err := gitExec(ctx, repoTop, "diff-tree", "-r", "-M", "--no-commit-id", "--name-status", "-z", treeA, treeB)
	if err != nil {
		return nil, err
	}
	numstatOut, err := gitExec(ctx, repoTop, "diff-tree", "-r", "-M", "--no-commit-id", "--numstat", "-z", treeA, treeB)
	if err != nil {
		return nil, err
	}

	type statInfo struct {
		add    int
		del    int
		binary bool
	}
	stats := make(map[string]statInfo)
	numParts := bytes.Split(numstatOut, []byte{0})
	for i := 0; i < len(numParts); i++ {
		rec := string(numParts[i])
		if rec == "" {
			continue
		}
		fields := strings.SplitN(rec, "\t", 3)
		if len(fields) < 3 {
			continue
		}
		path := filepath.ToSlash(fields[2])
		if path == "" && i+2 < len(numParts) {
			// Rename in -z numstat: "<add>\t<del>\t\0<old>\0<new>\0"
			path = filepath.ToSlash(string(numParts[i+2]))
			i += 2
		}
		if fields[0] == "-" && fields[1] == "-" {
			stats[path] = statInfo{binary: true}
		} else {
			a, _ := strconv.Atoi(fields[0])
			d, _ := strconv.Atoi(fields[1])
			stats[path] = statInfo{add: a, del: d}
		}
	}

	parts := bytes.Split(statusOut, []byte{0})
	var changes []FileChange
	for i := 0; i < len(parts); i++ {
		code := string(parts[i])
		if code == "" {
			continue
		}
		var fc FileChange
		switch {
		case strings.HasPrefix(code, "R"):
			if i+2 >= len(parts) {
				break
			}
			fc.Status = "renamed"
			fc.OldPath = filepath.ToSlash(string(parts[i+1]))
			fc.Path = filepath.ToSlash(string(parts[i+2]))
			i += 2
		case strings.HasPrefix(code, "C"):
			if i+2 >= len(parts) {
				break
			}
			fc.Status = "added"
			fc.Path = filepath.ToSlash(string(parts[i+2]))
			i += 2
		default:
			if i+1 >= len(parts) {
				break
			}
			fc.Path = filepath.ToSlash(string(parts[i+1]))
			i++
			switch code[0] {
			case 'A':
				fc.Status = "added"
			case 'D':
				fc.Status = "deleted"
			default:
				fc.Status = "modified"
			}
		}
		if fc.Path == "" {
			continue
		}
		if st, ok := stats[fc.Path]; ok {
			fc.IsBinary = st.binary
			fc.Additions = st.add
			fc.Deletions = st.del
		}
		if !fc.IsBinary {
			patchArgs := []string{"diff", "--no-ext-diff", treeA, treeB, "--", fc.Path}
			if fc.OldPath != "" {
				patchArgs = append(patchArgs, fc.OldPath)
			}
			if patchOut, patchErr := gitExec(ctx, repoTop, patchArgs...); patchErr == nil {
				fc.Patch = string(patchOut)
			}
		}
		changes = append(changes, fc)
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes, nil
}

func diffPlainMaps(before, after map[string]PlainFileSnapshot) []FileChange {
	seen := make(map[string]bool)
	var paths []string
	for p := range before {
		seen[p] = true
		paths = append(paths, p)
	}
	for p := range after {
		if !seen[p] {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)

	var changes []FileChange
	for _, p := range paths {
		oldF, inBefore := before[p]
		newF, inAfter := after[p]
		switch {
		case !inBefore && inAfter:
			fc := FileChange{Path: p, Status: "added", IsBinary: newF.IsBinary}
			if !newF.IsBinary {
				fc.Patch, fc.Additions, fc.Deletions = buildPlainPatch(p, "", newF.Content, "added")
			}
			changes = append(changes, fc)
		case inBefore && !inAfter:
			fc := FileChange{Path: p, Status: "deleted", IsBinary: oldF.IsBinary}
			if !oldF.IsBinary {
				fc.Patch, fc.Additions, fc.Deletions = buildPlainPatch(p, oldF.Content, "", "deleted")
			}
			changes = append(changes, fc)
		case oldF.Hash != newF.Hash || oldF.Size != newF.Size:
			isBin := oldF.IsBinary || newF.IsBinary
			fc := FileChange{Path: p, Status: "modified", IsBinary: isBin}
			if !isBin {
				fc.Patch, fc.Additions, fc.Deletions = buildPlainPatch(p, oldF.Content, newF.Content, "modified")
			}
			changes = append(changes, fc)
		}
	}
	return changes
}

func buildPlainPatch(path, oldText, newText, status string) (string, int, int) {
	oldLines := splitNonEmptyLines(oldText)
	newLines := splitNonEmptyLines(newText)

	var b strings.Builder
	switch status {
	case "added":
		fmt.Fprintf(&b, "--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", path, len(newLines))
		for _, l := range newLines {
			b.WriteByte('+')
			b.WriteString(l)
			b.WriteByte('\n')
		}
		return b.String(), len(newLines), 0
	case "deleted":
		fmt.Fprintf(&b, "--- a/%s\n+++ /dev/null\n@@ -1,%d +0,0 @@\n", path, len(oldLines))
		for _, l := range oldLines {
			b.WriteByte('-')
			b.WriteString(l)
			b.WriteByte('\n')
		}
		return b.String(), 0, len(oldLines)
	default:
		fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n", path, path, len(oldLines), len(newLines))
		for _, l := range oldLines {
			b.WriteByte('-')
			b.WriteString(l)
			b.WriteByte('\n')
		}
		for _, l := range newLines {
			b.WriteByte('+')
			b.WriteString(l)
			b.WriteByte('\n')
		}
		return b.String(), len(newLines), len(oldLines)
	}
}

func splitNonEmptyLines(s string) []string {
	if s == "" {
		return nil
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	norm = strings.TrimSuffix(norm, "\n")
	if norm == "" {
		return nil
	}
	return strings.Split(norm, "\n")
}
