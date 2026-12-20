package resources

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// ErrSkillLocallyModified indicates an external skill has user edits on disk
// and requires explicit force=true confirmation before overwriting.
var ErrSkillLocallyModified = errors.New("skill has local modifications; confirm overwrite before updating")

// SkillUpdateStatus summarizes upstream update availability and local modification state.
type SkillUpdateStatus struct {
	SkillPath     string `json:"skillPath"`
	SkillName     string `json:"skillName"`
	SourceType    string `json:"sourceType"`
	Updatable     bool   `json:"updatable"`
	HasUpdate     bool   `json:"hasUpdate"`
	LocalModified bool   `json:"localModified"`
	CurrentRev    string `json:"currentRev,omitempty"`
	LatestRev     string `json:"latestRev,omitempty"`
	Error         string `json:"error,omitempty"`
}

func shortDigest(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

func detectLocalModified(skillDir string, meta skillInstallMeta) bool {
	if meta.ContentSHA256 == "" {
		return false
	}
	curHash, err := computeSkillContentHash(skillDir)
	if err != nil {
		return false
	}
	return curHash != meta.ContentSHA256
}

// CheckSkillUpdate checks whether an externally imported skill has an upstream or local-source update.
func (s *Service) CheckSkillUpdate(ctx context.Context, skillPath string, fetchBytes func(context.Context, string) ([]byte, error)) SkillUpdateStatus {
	st := SkillUpdateStatus{SkillPath: skillPath}
	skillDir, err := s.validateManagedSkillPath(skillPath)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	if doc, docErr := ReadSkillDocument(skillPath); docErr == nil {
		st.SkillName = doc.Name
	}
	meta := readSkillMetaRecord(skillDir)
	st.SourceType = strings.TrimSpace(meta.SourceType)
	if st.SourceType == "" && strings.TrimSpace(meta.SourceURL) != "" {
		// Backward compatibility with pre-meta-v2 URL installs.
		st.SourceType = inferSourceTypeFromURL(meta.SourceURL)
		if st.SourceType == "git" && meta.RepoURL == "" {
			meta.RepoURL, meta.Ref, meta.Subdir = splitGitRepoRefAndSubdir(meta.SourceURL)
		}
	}
	st.LocalModified = detectLocalModified(skillDir, meta)

	switch st.SourceType {
	case "git":
		st.Updatable = true
		repoURL := strings.TrimSpace(meta.RepoURL)
		if repoURL == "" && meta.SourceURL != "" {
			repoURL, meta.Ref, _ = splitGitRepoRefAndSubdir(meta.SourceURL)
		}
		if repoURL == "" {
			st.Error = "missing git repository URL"
			return st
		}
		st.CurrentRev = shortDigest(meta.CommitSHA)
		latestSHA, err := gitRemoteHeadSHA(ctx, repoURL, meta.Ref)
		if err != nil {
			st.Error = err.Error()
			return st
		}
		st.LatestRev = shortDigest(latestSHA)
		st.HasUpdate = latestSHA != "" && latestSHA != meta.CommitSHA

	case "raw-md", "zip-url":
		st.Updatable = true
		if fetchBytes == nil {
			st.Error = "HTTP download transport unavailable"
			return st
		}
		targetURL := strings.TrimSpace(meta.SourceURL)
		if st.SourceType == "raw-md" {
			targetURL = normalizeRawMarkdownURL(targetURL)
		}
		if targetURL == "" {
			st.Error = "missing source URL"
			return st
		}
		st.CurrentRev = shortDigest(meta.RemoteSHA256)
		data, err := fetchBytes(ctx, targetURL)
		if err != nil {
			st.Error = err.Error()
			return st
		}
		latestHash := sha256Hex(data)
		st.LatestRev = shortDigest(latestHash)
		st.HasUpdate = meta.RemoteSHA256 == "" || latestHash != meta.RemoteSHA256

	case "local-dir":
		st.Updatable = true
		srcDir := strings.TrimSpace(meta.SourcePath)
		if srcDir == "" {
			st.Error = "missing source directory path"
			return st
		}
		info, err := os.Stat(srcDir)
		if err != nil || !info.IsDir() {
			st.Error = "source directory unavailable"
			return st
		}
		st.CurrentRev = shortDigest(meta.RemoteSHA256)
		latestHash, err := computeSkillContentHash(srcDir)
		if err != nil {
			st.Error = err.Error()
			return st
		}
		st.LatestRev = shortDigest(latestHash)
		st.HasUpdate = meta.RemoteSHA256 == "" || latestHash != meta.RemoteSHA256

	case "local-zip":
		st.Updatable = true
		zipPath := strings.TrimSpace(meta.SourcePath)
		if zipPath == "" {
			st.Error = "missing source archive path"
			return st
		}
		data, err := os.ReadFile(zipPath)
		if err != nil {
			st.Error = "source archive unavailable"
			return st
		}
		st.CurrentRev = shortDigest(meta.RemoteSHA256)
		latestHash := sha256Hex(data)
		st.LatestRev = shortDigest(latestHash)
		st.HasUpdate = meta.RemoteSHA256 == "" || latestHash != meta.RemoteSHA256

	default:
		st.Updatable = false
	}
	return st
}

// CheckAllSkillUpdates checks updates concurrently for all installed updatable skills.
func (s *Service) CheckAllSkillUpdates(ctx context.Context, projectID string, companionSlugs []string, fetchBytes func(context.Context, string) ([]byte, error)) ([]SkillUpdateStatus, error) {
	set, err := s.CodeResourcesAllCompanions(projectID, companionSlugs)
	if err != nil {
		return nil, err
	}
	var targets []CodeSkill
	for _, sk := range set.Skills {
		if sk.SourceType != "" || sk.SourceURL != "" || sk.SourcePath != "" {
			targets = append(targets, sk)
		}
	}
	results := make([]SkillUpdateStatus, len(targets))
	if len(targets) == 0 {
		return results, nil
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, sk := range targets {
		wg.Add(1)
		go func(idx int, skill CodeSkill) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = SkillUpdateStatus{
					SkillPath:  skill.Path,
					SkillName:  skill.Name,
					SourceType: skill.SourceType,
					Updatable:  true,
					Error:      ctx.Err().Error(),
				}
				return
			}
			results[idx] = s.CheckSkillUpdate(ctx, skill.Path, fetchBytes)
		}(i, sk)
	}
	wg.Wait()
	return results, nil
}

// UpdateSkill fetches the latest upstream/source version of an externally imported skill
// and atomically replaces the installed skill directory while preserving its scope and install time.
func (s *Service) UpdateSkill(ctx context.Context, skillPath string, force bool, fetchBytes func(context.Context, string) ([]byte, error)) (CodeSkill, error) {
	skillDir, err := s.validateManagedSkillPath(skillPath)
	if err != nil {
		return CodeSkill{}, err
	}
	meta := readSkillMetaRecord(skillDir)
	sourceType := strings.TrimSpace(meta.SourceType)
	if sourceType == "" && strings.TrimSpace(meta.SourceURL) != "" {
		sourceType = inferSourceTypeFromURL(meta.SourceURL)
		if sourceType == "git" && meta.RepoURL == "" {
			meta.RepoURL, meta.Ref, meta.Subdir = splitGitRepoRefAndSubdir(meta.SourceURL)
		}
		meta.SourceType = sourceType
	}
	if sourceType == "" {
		return CodeSkill{}, errors.New("skill has no external import source metadata")
	}
	if !force && detectLocalModified(skillDir, meta) {
		return CodeSkill{}, ErrSkillLocallyModified
	}

	parentDir := filepath.Dir(skillDir)
	stageParent, err := os.MkdirTemp(parentDir, ".skill-update-*")
	if err != nil {
		return CodeSkill{}, err
	}
	defer func() { _ = os.RemoveAll(stageParent) }()

	stageDir := filepath.Join(stageParent, filepath.Base(skillDir))
	nextMeta := meta
	if nextMeta.InstalledAt == "" {
		nextMeta.InstalledAt = nowRFC3339()
	}

	switch sourceType {
	case "git":
		repoURL := strings.TrimSpace(meta.RepoURL)
		if repoURL == "" {
			repoURL, nextMeta.Ref, nextMeta.Subdir = splitGitRepoRefAndSubdir(meta.SourceURL)
		}
		if err := validateSkillSubdir(nextMeta.Subdir); err != nil {
			return CodeSkill{}, err
		}
		cloneDir := filepath.Join(stageParent, "repo")
		if err := gitShallowClone(ctx, repoURL, nextMeta.Ref, cloneDir); err != nil {
			return CodeSkill{}, err
		}
		nextMeta.RepoURL = repoURL
		nextMeta.CommitSHA = gitHeadSHA(ctx, cloneDir)
		if nextMeta.Ref == "" {
			nextMeta.Ref = gitCurrentRef(ctx, cloneDir)
		}
		srcCandidate := cloneDir
		if nextMeta.Subdir != "" {
			srcCandidate = filepath.Join(cloneDir, filepath.FromSlash(nextMeta.Subdir))
		}
		if _, err := os.Stat(filepath.Join(srcCandidate, "SKILL.md")); err != nil {
			if nextMeta.Subdir != "" {
				return CodeSkill{}, fmt.Errorf("SKILL.md not found in subdirectory %q", nextMeta.Subdir)
			}
			var found []string
			_ = filepath.WalkDir(cloneDir, func(p string, d os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return nil
				}
				if d.IsDir() && d.Name() == ".git" {
					return filepath.SkipDir
				}
				if !d.IsDir() && d.Name() == "SKILL.md" {
					found = append(found, filepath.Dir(p))
				}
				return nil
			})
			if len(found) != 1 {
				return CodeSkill{}, errors.New("unable to locate SKILL.md in updated git repository")
			}
			srcCandidate = found[0]
			if rel, relErr := filepath.Rel(cloneDir, srcCandidate); relErr == nil && rel != "." {
				nextMeta.Subdir = filepath.ToSlash(rel)
			}
		}
		if err := stageSkillFromDir(srcCandidate, stageDir); err != nil {
			return CodeSkill{}, err
		}

	case "raw-md":
		if fetchBytes == nil {
			return CodeSkill{}, errors.New("HTTP download transport unavailable")
		}
		rawTarget := normalizeRawMarkdownURL(meta.SourceURL)
		data, err := fetchBytes(ctx, rawTarget)
		if err != nil {
			return CodeSkill{}, err
		}
		if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
			if err := stageSkillFromZipBytes(data, stageDir); err != nil {
				return CodeSkill{}, err
			}
			nextMeta.SourceType = "zip-url"
			nextMeta.RemoteSHA256 = sha256Hex(data)
		} else {
			fm, body, err := Frontmatter(string(data))
			if err != nil {
				return CodeSkill{}, err
			}
			name, desc, err := validateSkillMeta(fm["name"], fm["description"])
			if err != nil {
				return CodeSkill{}, err
			}
			if err := os.MkdirAll(stageDir, 0700); err != nil {
				return CodeSkill{}, err
			}
			if err := os.WriteFile(filepath.Join(stageDir, "SKILL.md"), []byte(FormatSkillMarkdown(name, desc, body)), 0600); err != nil {
				return CodeSkill{}, err
			}
			nextMeta.RemoteSHA256 = sha256Hex(data)
		}

	case "zip-url":
		if fetchBytes == nil {
			return CodeSkill{}, errors.New("HTTP download transport unavailable")
		}
		data, err := fetchBytes(ctx, meta.SourceURL)
		if err != nil {
			return CodeSkill{}, err
		}
		if err := stageSkillFromZipBytes(data, stageDir); err != nil {
			return CodeSkill{}, err
		}
		nextMeta.RemoteSHA256 = sha256Hex(data)

	case "local-dir":
		if strings.TrimSpace(meta.SourcePath) == "" {
			return CodeSkill{}, errors.New("missing local source directory")
		}
		if err := stageSkillFromDir(meta.SourcePath, stageDir); err != nil {
			return CodeSkill{}, err
		}
		if h, err := computeSkillContentHash(stageDir); err == nil {
			nextMeta.RemoteSHA256 = h
		}

	case "local-zip":
		if strings.TrimSpace(meta.SourcePath) == "" {
			return CodeSkill{}, errors.New("missing local archive path")
		}
		data, err := os.ReadFile(meta.SourcePath)
		if err != nil {
			return CodeSkill{}, err
		}
		if err := stageSkillFromZipBytes(data, stageDir); err != nil {
			return CodeSkill{}, err
		}
		nextMeta.RemoteSHA256 = sha256Hex(data)

	default:
		return CodeSkill{}, fmt.Errorf("unsupported update source type %q", sourceType)
	}

	doc, err := ReadSkillDocument(filepath.Join(stageDir, "SKILL.md"))
	if err != nil {
		return CodeSkill{}, fmt.Errorf("validate updated SKILL.md: %w", err)
	}
	name, desc, err := validateSkillMeta(doc.Name, doc.Description)
	if err != nil {
		return CodeSkill{}, err
	}
	if contentHash, hashErr := computeSkillContentHash(stageDir); hashErr == nil {
		nextMeta.ContentSHA256 = contentHash
	}
	nextMeta.UpdatedAt = nowRFC3339()
	writeSkillMetaRecord(stageDir, nextMeta)

	// Atomic swap: move old dir to backup, move staged dir in, remove backup.
	backupDir := filepath.Join(stageParent, "backup")
	if err := os.Rename(skillDir, backupDir); err != nil {
		return CodeSkill{}, err
	}
	if err := os.Rename(stageDir, skillDir); err != nil {
		_ = os.Rename(backupDir, skillDir)
		return CodeSkill{}, err
	}
	_ = os.RemoveAll(backupDir)

	source, ownerCompanion := inferScopeFromSkillDir(s.Dir, skillDir)
	return CodeSkill{
		Name:                   name,
		Description:            desc,
		Path:                   filepath.Join(skillDir, "SKILL.md"),
		Dir:                    skillDir,
		Source:                 source,
		OwnerCompanion:             ownerCompanion,
		SourceType:             nextMeta.SourceType,
		SourceURL:              nextMeta.SourceURL,
		SourcePath:             nextMeta.SourcePath,
		GitHubOwner:            nextMeta.GitHubOwner,
		CommitSHA:              nextMeta.CommitSHA,
		UpdatedAt:              nextMeta.UpdatedAt,
		LocalModified:          false,
		DisableModelInvocation: doc.DisableModelInvocation,
	}, nil
}

func inferSourceTypeFromURL(rawURL string) string {
	low := strings.ToLower(strings.TrimSpace(rawURL))
	if strings.HasSuffix(low, ".zip") {
		return "zip-url"
	}
	if strings.HasSuffix(low, ".md") {
		return "raw-md"
	}
	return "git"
}

func inferScopeFromSkillDir(serviceDir, skillDir string) (source, ownerCompanion string) {
	parent := filepath.Dir(skillDir)
	grand := filepath.Dir(parent)
	if filepath.Base(grand) == ".tangbao" {
		return "project", ""
	}
	if strings.TrimSpace(serviceDir) != "" {
		if baseAbs, err := filepath.Abs(serviceDir); err == nil {
			companionsRoot := filepath.Join(baseAbs, "companions")
			if rel, relErr := filepath.Rel(companionsRoot, skillDir); relErr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				parts := strings.Split(rel, string(filepath.Separator))
				if len(parts) >= 3 && parts[1] == "skills" {
					return "companion", parts[0]
				}
			}
		}
	}
	return "global", ""
}

func gitRemoteHeadSHA(ctx context.Context, repoURL, ref string) (string, error) {
	cleanURL, err := validateGitRepoURL(repoURL)
	if err != nil {
		return "", err
	}
	cleanRef, err := validateGitRef(ref)
	if err != nil {
		return "", err
	}
	target := "HEAD"
	if cleanRef != "" {
		target = cleanRef
	}
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--", cleanURL, target)
	cmd.Env = gitSkillEnv()
	hideCommandWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return "", fmt.Errorf("git ls-remote failed: %s", detail)
		}
		return "", fmt.Errorf("git ls-remote failed: %w", err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 && fields[0] != "" {
			return strings.TrimSpace(fields[0]), nil
		}
	}
	return "", fmt.Errorf("ref %q not found on remote", target)
}

func stageSkillFromDir(srcDir, dstDir string) error {
	absSrc, err := filepath.Abs(strings.TrimSpace(srcDir))
	if err != nil {
		return err
	}
	doc, err := ReadSkillDocument(filepath.Join(absSrc, "SKILL.md"))
	if err != nil {
		return fmt.Errorf("read SKILL.md: %w", err)
	}
	if _, _, err := validateSkillMeta(doc.Name, doc.Description); err != nil {
		return err
	}
	return copyDirFiltered(absSrc, dstDir)
}

func stageSkillFromZipBytes(data []byte, dstDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	_, _, _, err = extractSkillZip(zr, dstDir)
	return err
}
