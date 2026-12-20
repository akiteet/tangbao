package codediff

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"tangbao/internal/winproc"
)

// ComputeDiff computes a 3-layer trustworthy diff for Git repositories and
// plain non-Git directories without ever mutating the real .git/index or .git/objects.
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
		baseRef, err = resolveEmptyGitTree(ctx, repoTop)
		if err != nil {
			return DiffResult{}, err
		}
	}

	targetTree := cur.TreeHash
	var extraEnv []string
	if targetTree == "" || !gitTreeObjectExists(ctx, repoTop, targetTree) {
		var cleanup func()
		targetTree, extraEnv, cleanup, err = materializeEphemeralWorkingTree(ctx, repoTop, cur.HeadCommit)
		if err != nil {
			return DiffResult{}, err
		}
		defer cleanup()
	}

	files, err := diffGitTrees(ctx, repoTop, extraEnv, baseRef, targetTree)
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
		beforeTree, err = resolveEmptyGitTree(ctx, repoTop)
		if err != nil {
			return DiffResult{}, err
		}
	} else if !gitTreeObjectExists(ctx, repoTop, beforeTree) {
		if turn.Before.HeadCommit != "" {
			beforeTree = turn.Before.HeadCommit
		} else {
			beforeTree, err = resolveEmptyGitTree(ctx, repoTop)
			if err != nil {
				return DiffResult{}, err
			}
		}
	}

	afterTree := after.TreeHash
	var extraEnv []string
	if afterTree == "" || !gitTreeObjectExists(ctx, repoTop, afterTree) {
		var cleanup func()
		afterTree, extraEnv, cleanup, err = materializeEphemeralWorkingTree(ctx, repoTop, after.HeadCommit)
		if err != nil {
			return DiffResult{}, err
		}
		defer cleanup()
	}

	allChanges, err := diffGitTrees(ctx, repoTop, extraEnv, beforeTree, afterTree)
	if err != nil {
		return DiffResult{}, err
	}

	changedPaths := make([]string, 0, len(allChanges))
	for _, fc := range allChanges {
		changedPaths = append(changedPaths, fc.Path)
	}

	mergeOnly := upstreamMergeOnlyFilesEnv(ctx, repoTop, extraEnv, turn.Before.HeadCommit, after.HeadCommit, afterTree, changedPaths)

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
	out, err := gitExecEnv(ctx, cwd, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.Clean(filepath.FromSlash(strings.TrimSpace(string(out)))), nil
}

func resolveEmptyGitTree(ctx context.Context, repoTop string) (string, error) {
	out, err := gitExecEnv(ctx, repoTop, nil, "hash-object", "-t", "tree", os.DevNull)
	if err != nil {
		return "", fmt.Errorf("resolve empty tree: %w", err)
	}
	hash := strings.TrimSpace(string(out))
	if hash == "" {
		return "", fmt.Errorf("resolve empty tree: empty output")
	}
	return hash, nil
}

func gitTreeObjectExists(ctx context.Context, repoTop, treeHash string) bool {
	if strings.TrimSpace(treeHash) == "" || strings.HasPrefix(treeHash, "-") {
		return false
	}
	_, err := gitExecEnv(ctx, repoTop, nil, "cat-file", "-e", treeHash+"^{tree}")
	return err == nil
}

func materializeEphemeralWorkingTree(ctx context.Context, repoTop, headCommit string) (string, []string, func(), error) {
	objOut, err := gitExecEnv(ctx, repoTop, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", nil, nil, err
	}
	realObj := filepath.Clean(filepath.FromSlash(strings.TrimSpace(string(objOut))))

	tmpDir, err := os.MkdirTemp("", "tangbao-codediff-*")
	if err != nil {
		return "", nil, nil, fmt.Errorf("create temp diff dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }

	tmpIndex := filepath.Join(tmpDir, "index")
	tmpObj := filepath.Join(tmpDir, "objects")
	if err := os.MkdirAll(tmpObj, 0o700); err != nil {
		cleanup()
		return "", nil, nil, fmt.Errorf("create temp objects dir: %w", err)
	}

	altDirs := realObj
	if existing := strings.TrimSpace(os.Getenv("GIT_ALTERNATE_OBJECT_DIRECTORIES")); existing != "" {
		altDirs = realObj + string(os.PathListSeparator) + existing
	}
	objEnv := []string{
		"GIT_OBJECT_DIRECTORY=" + tmpObj,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + altDirs,
	}
	indexEnv := append([]string{"GIT_INDEX_FILE=" + tmpIndex}, objEnv...)

	if headCommit != "" {
		if _, err := gitExecEnv(ctx, repoTop, indexEnv, "read-tree", headCommit); err != nil {
			cleanup()
			return "", nil, nil, err
		}
	} else {
		if _, err := gitExecEnv(ctx, repoTop, indexEnv, "read-tree", "--empty"); err != nil {
			cleanup()
			return "", nil, nil, err
		}
	}
	if _, err := gitExecEnv(ctx, repoTop, indexEnv, "add", "-A"); err != nil {
		cleanup()
		return "", nil, nil, err
	}
	out, err := gitExecEnv(ctx, repoTop, indexEnv, "write-tree")
	if err != nil {
		cleanup()
		return "", nil, nil, err
	}
	return strings.TrimSpace(string(out)), objEnv, cleanup, nil
}

func upstreamMergeOnlyFilesEnv(ctx context.Context, repoTop string, extraEnv []string, beforeHead, afterHead, afterTree string, changedPaths []string) map[string]bool {
	result := make(map[string]bool)
	if beforeHead == "" || afterHead == "" || beforeHead == afterHead || afterTree == "" || len(changedPaths) == 0 {
		return result
	}
	out, err := gitExecEnv(ctx, repoTop, extraEnv, "rev-list", "--merges", "--parents", beforeHead+".."+afterHead)
	if err != nil {
		return result
	}
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(string(out)), "\r\n", "\n"), "\n")
	var upstreamParents []string
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) >= 3 {
			upstreamParents = append(upstreamParents, fields[2:]...)
		}
	}
	if len(upstreamParents) == 0 {
		return result
	}
	for _, parent := range upstreamParents {
		diffOut, err := gitExecEnv(ctx, repoTop, extraEnv, "diff-tree", "-r", "--no-commit-id", "--name-only", "-z", parent, afterTree)
		if err != nil {
			continue
		}
		differsFromParent := make(map[string]bool)
		for _, raw := range bytes.Split(diffOut, []byte{0}) {
			if len(raw) > 0 {
				differsFromParent[filepath.ToSlash(string(raw))] = true
			}
		}
		for _, p := range changedPaths {
			if !differsFromParent[p] {
				result[p] = true
			}
		}
	}
	return result
}

func gitExecEnv(ctx context.Context, root string, extraEnv []string, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	winproc.Hide(cmd)
	env := os.Environ()
	env = setEnvVar(env, "LC_ALL", "C")
	env = setEnvVar(env, "LANG", "C")
	env = setEnvVar(env, "LANGUAGE", "C")
	for _, kv := range extraEnv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env = setEnvVar(env, k, v)
		}
	}
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func setEnvVar(base []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if runtime.GOOS == "windows" {
			if len(kv) >= len(prefix) && strings.EqualFold(kv[:len(prefix)], prefix) {
				continue
			}
		} else if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, prefix+value)
}

func diffGitTrees(ctx context.Context, repoTop string, extraEnv []string, treeA, treeB string) ([]FileChange, error) {
	if treeA == treeB {
		return nil, nil
	}

	statusOut, err := gitExecEnv(ctx, repoTop, extraEnv, "diff-tree", "-r", "-M", "--no-commit-id", "--name-status", "-z", treeA, treeB)
	if err != nil {
		return nil, err
	}
	numstatOut, err := gitExecEnv(ctx, repoTop, extraEnv, "diff-tree", "-r", "-M", "--no-commit-id", "--numstat", "-z", treeA, treeB)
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
			patchArgs := []string{"--literal-pathspecs", "diff", "--no-ext-diff", treeA, treeB, "--", fc.Path}
			if fc.OldPath != "" {
				patchArgs = append(patchArgs, fc.OldPath)
			}
			if patchOut, patchErr := gitExecEnv(ctx, repoTop, extraEnv, patchArgs...); patchErr == nil {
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
