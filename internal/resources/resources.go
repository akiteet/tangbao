package resources

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type CodeSkill struct {
	Name                   string `json:"name"`
	Description            string `json:"description"`
	Path                   string `json:"path"`
	Dir                    string `json:"dir,omitempty"`
	Source                 string `json:"source"`
	OwnerCompanion             string `json:"ownerCompanion,omitempty"`
	SourceType             string `json:"sourceType,omitempty"`
	SourceURL              string `json:"sourceUrl,omitempty"`
	SourcePath             string `json:"sourcePath,omitempty"`
	GitHubOwner            string `json:"githubOwner,omitempty"`
	CommitSHA              string `json:"commitSha,omitempty"`
	UpdatedAt              string `json:"updatedAt,omitempty"`
	LocalModified          bool   `json:"localModified,omitempty"`
	Disabled               bool   `json:"disabled"`
	DisableModelInvocation bool   `json:"disableModelInvocation"`
}

type CodePrompt struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	ArgumentHint string `json:"argumentHint"`
	Body         string `json:"body"`
	Path         string `json:"path"`
	Source       string `json:"source"`
}

type CodeResourceSet struct {
	Skills  []CodeSkill  `json:"skills"`
	Prompts []CodePrompt `json:"prompts"`
	Cwd     string       `json:"cwd"`
}

type Service struct {
	Dir                string
	Settings           func() (map[string]any, error)
	ResolveProjectPath func(string) (string, error)
}

// frontmatter reads the scalar metadata used by skills and templates. Literal
// and folded blocks are accepted as well as quoted and plain YAML scalars.
func Frontmatter(data string) (map[string]string, string, error) {
	if !strings.HasPrefix(data, "---\n") && !strings.HasPrefix(data, "---\r\n") {
		return map[string]string{}, data, nil
	}
	start := strings.IndexByte(data, '\n') + 1
	end, bodyStart := -1, -1
	for pos := start; pos <= len(data); {
		next := strings.IndexByte(data[pos:], '\n')
		lineEnd := len(data)
		if next >= 0 {
			lineEnd = pos + next
		}
		if strings.TrimSuffix(data[pos:lineEnd], "\r") == "---" {
			end = pos
			bodyStart = lineEnd
			if next >= 0 {
				bodyStart++
			}
			break
		}
		if next < 0 {
			break
		}
		pos = lineEnd + 1
	}
	if end < 0 {
		return nil, "", errors.New("unterminated frontmatter")
	}
	body := data[bodyStart:]
	lines := strings.Split(strings.ReplaceAll(strings.TrimSuffix(data[start:end], "\n"), "\r\n", "\n"), "\n")
	values := make(map[string]string)
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		key, raw, ok := strings.Cut(line, ":")
		if !ok {
			return nil, "", fmt.Errorf("invalid frontmatter line %q", line)
		}
		key, raw = strings.TrimSpace(key), strings.TrimSpace(raw)
		if raw == "|" || raw == "|-" || raw == "|+" || raw == ">" || raw == ">-" || raw == ">+" {
			var block []string
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], " ") || strings.TrimSpace(lines[i+1]) == "") {
				i++
				block = append(block, strings.TrimSpace(lines[i]))
			}
			sep := "\n"
			if raw[0] == '>' {
				sep = " "
			}
			values[key] = strings.Join(block, sep)
			continue
		}
		if strings.HasPrefix(raw, "\"") {
			v, err := strconv.Unquote(raw)
			if err != nil {
				return nil, "", err
			}
			values[key] = v
		} else if strings.HasPrefix(raw, "'") {
			if len(raw) < 2 || raw[len(raw)-1] != '\'' {
				return nil, "", errors.New("invalid quoted scalar")
			}
			values[key] = strings.ReplaceAll(raw[1:len(raw)-1], "''", "'")
		} else {
			if pos := strings.Index(raw, " #"); pos >= 0 {
				raw = raw[:pos]
			}
			values[key] = strings.TrimSpace(raw)
		}
	}
	return values, body, nil
}

func (s *Service) CodeResources(projectID string) (CodeResourceSet, error) {
	return s.codeResourcesWithCompanions(projectID, nil, true)
}

func (s *Service) CodeResourcesForCompanion(projectID, companionSlug string) (CodeResourceSet, error) {
	var slugs []string
	if companionSlug != "" && !strings.ContainsAny(companionSlug, `/\`) && companionSlug != "." && companionSlug != ".." {
		slugs = []string{companionSlug}
	}
	return s.codeResourcesWithCompanions(projectID, slugs, false)
}

// CodeResourcesAllCompanions scans global skills, project skills, and any legacy
// companion-specific skill directories for the provided companion slugs.
func (s *Service) CodeResourcesAllCompanions(projectID string, companionSlugs []string) (CodeResourceSet, error) {
	clean := make([]string, 0, len(companionSlugs))
	for _, slug := range companionSlugs {
		if slug != "" && !strings.ContainsAny(slug, `/\`) && slug != "." && slug != ".." {
			clean = append(clean, slug)
		}
	}
	return s.codeResourcesWithCompanions(projectID, clean, false)
}

func (s *Service) codeResourcesWithCompanions(projectID string, companionSlugs []string, applyGlobalDisabled bool) (CodeResourceSet, error) {
	result := CodeResourceSet{Skills: []CodeSkill{}, Prompts: []CodePrompt{}}
	if applyGlobalDisabled && s.Settings == nil {
		return result, errors.New("state service unavailable")
	}
	root := ""
	if projectID != "" {
		var err error
		root, err = s.ResolveProjectPath(projectID)
		if err != nil {
			return result, err
		}
		root, err = filepath.Abs(root)
		if err != nil {
			return result, err
		}
		result.Cwd = root
	}
	var disabled map[string]bool
	if applyGlobalDisabled {
		settings, err := s.Settings()
		if err != nil {
			return result, err
		}
		disabled = ParseDisabledSkills(settings)
	}
	roots := []struct {
		path, source, ownerCompanion string
		ensure                   bool
	}{
		{filepath.Join(s.Dir, "skills"), "global", "", true},
	}
	for _, slug := range companionSlugs {
		roots = append(roots, struct {
			path, source, ownerCompanion string
			ensure                   bool
		}{filepath.Join(s.Dir, "companions", slug, "skills"), "companion", slug, false})
	}
	if root != "" {
		roots = append(roots, struct {
			path, source, ownerCompanion string
			ensure                   bool
		}{filepath.Join(root, ".tangbao", "skills"), "project", "", true})
	}
	seen := map[string]bool{}
	for _, r := range roots {
		if r.ensure {
			if err := EnsureCodeResourceDirectory(r.path, os.MkdirAll); err != nil {
				return result, err
			}
		} else if _, err := os.Stat(r.path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(r.path, func(path string, d os.DirEntry, walkErr error) error {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || d.Name() != "SKILL.md" {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			meta, _, err := Frontmatter(string(data))
			if err != nil {
				return nil
			}
			name, desc := strings.TrimSpace(meta["name"]), strings.TrimSpace(meta["description"])
			if name == "" || desc == "" {
				return nil
			}
			dedupKey := name
			if r.ownerCompanion != "" {
				dedupKey = "companion:" + r.ownerCompanion + ":" + name
			}
			if seen[dedupKey] {
				return nil
			}
			seen[dedupKey] = true
			abs, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			skillDir := filepath.Dir(abs)
			metaRec := readSkillMetaRecord(skillDir)
			srcURL := strings.TrimSpace(metaRec.SourceURL)
			ghOwner := strings.TrimSpace(metaRec.GitHubOwner)
			if srcURL == "" {
				for _, key := range []string{"source-url", "repository", "homepage"} {
					if cand := strings.TrimSpace(meta[key]); cand != "" {
						srcURL = cand
						break
					}
				}
			}
			if ghOwner == "" && srcURL != "" {
				ghOwner = ExtractGitHubOwner(srcURL)
			}
			localModified := false
			if metaRec.ContentSHA256 != "" {
				if curHash, hashErr := computeSkillContentHash(skillDir); hashErr == nil && curHash != "" {
					localModified = curHash != metaRec.ContentSHA256
				}
			}
			result.Skills = append(result.Skills, CodeSkill{
				Name:                   name,
				Description:            desc,
				Path:                   abs,
				Dir:                    skillDir,
				Source:                 r.source,
				OwnerCompanion:             r.ownerCompanion,
				SourceType:             strings.TrimSpace(metaRec.SourceType),
				SourceURL:              srcURL,
				SourcePath:             strings.TrimSpace(metaRec.SourcePath),
				GitHubOwner:            ghOwner,
				CommitSHA:              strings.TrimSpace(metaRec.CommitSHA),
				UpdatedAt:              strings.TrimSpace(metaRec.UpdatedAt),
				LocalModified:          localModified,
				Disabled:               disabled[name],
				DisableModelInvocation: strings.EqualFold(meta["disable-model-invocation"], "true"),
			})
			return nil
		})
		if err != nil {
			return result, err
		}
	}
	promptRoots := []struct{ path, source string }{{filepath.Join(s.Dir, "prompts"), "global"}}
	if root != "" {
		promptRoots = append(promptRoots, struct{ path, source string }{filepath.Join(root, ".tangbao", "prompts"), "project"})
	}
	for _, r := range promptRoots {
		entries, err := os.ReadDir(r.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return result, err
		}
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
				continue
			}
			path, err := filepath.Abs(filepath.Join(r.path, entry.Name()))
			if err != nil {
				return result, err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return result, err
			}
			meta, body, err := Frontmatter(string(data))
			if err != nil {
				return result, fmt.Errorf("%s: %w", path, err)
			}
			result.Prompts = append(result.Prompts, CodePrompt{Name: strings.TrimSuffix(entry.Name(), ".md"), Description: meta["description"], ArgumentHint: meta["argument-hint"], Body: body, Path: path, Source: r.source})
		}
	}
	return result, nil
}

// Existing skill directories are read-only discovery roots; only missing roots
// require filesystem mutation. Preserve filesystem errors and identify the path.
func EnsureCodeResourceDirectory(path string, mkdirAll func(string, os.FileMode) error) error {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("skill directory %q: %w", path, os.ErrExist)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat skill directory %q: %w", path, err)
	}
	if err := mkdirAll(path, 0700); err != nil {
		return fmt.Errorf("create skill directory %q: %w", path, err)
	}
	return nil
}

var skillNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

const (
	maxSkillZipEntries    = 512
	maxSkillZipFileBytes  = 10 << 20 // 10 MiB per uncompressed entry
	maxSkillZipTotalBytes = 50 << 20 // 50 MiB total uncompressed payload
)

// ImportSkill extracts one skill archive without replacing an existing skill.
func (s *Service) ImportSkill(projectPath, scope, archivePath string) (CodeSkill, error) {
	if scope != "global" && scope != "project" {
		return CodeSkill{}, errors.New("skill scope must be global or project")
	}
	return s.importSkillArchive(projectPath, scope, archivePath, true)
}

func (s *Service) importSkillArchive(targetID, scope, archivePath string, recordLocalMeta bool) (CodeSkill, error) {
	if s.Settings == nil {
		return CodeSkill{}, errors.New("state service unavailable")
	}
	if !strings.EqualFold(filepath.Ext(archivePath), ".zip") {
		return CodeSkill{}, errors.New("skill source must be a zip archive")
	}
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		return CodeSkill{}, err
	}
	defer archive.Close()
	name, description, _, err := parseSkillZipMetadata(&archive.Reader)
	if err != nil {
		return CodeSkill{}, err
	}
	skillsDir, err := s.skillsRoot(scope, targetID)
	if err != nil {
		return CodeSkill{}, err
	}
	directory := filepath.Join(skillsDir, name)
	if err := os.MkdirAll(skillsDir, 0700); err != nil {
		return CodeSkill{}, err
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		return CodeSkill{}, fmt.Errorf("import skill %q: %w", name, err)
	}
	_, _, disableModelInvocation, extractErr := extractSkillZip(&archive.Reader, directory)
	if extractErr != nil {
		return CodeSkill{}, errors.Join(extractErr, os.RemoveAll(directory))
	}
	sk := CodeSkill{
		Name:                   name,
		Description:            description,
		Path:                   filepath.Join(directory, "SKILL.md"),
		Dir:                    directory,
		Source:                 scope,
		Disabled:               false,
		DisableModelInvocation: disableModelInvocation,
	}
	if recordLocalMeta {
		absArch, _ := filepath.Abs(archivePath)
		rawZip, _ := os.ReadFile(archivePath)
		contentHash, _ := computeSkillContentHash(directory)
		now := nowRFC3339()
		m := skillInstallMeta{
			SourceType:    "local-zip",
			SourcePath:    absArch,
			RemoteSHA256:  sha256Hex(rawZip),
			ContentSHA256: contentHash,
			InstalledAt:   now,
			UpdatedAt:     now,
		}
		writeSkillMetaRecord(directory, m)
		sk.SourceType = m.SourceType
		sk.SourcePath = m.SourcePath
		sk.UpdatedAt = m.UpdatedAt
	}
	return sk, nil
}

func parseSkillZipMetadata(archive *zip.Reader) (name, description string, disableModelInvocation bool, err error) {
	if len(archive.File) > maxSkillZipEntries {
		return "", "", false, fmt.Errorf("archive exceeds maximum entry count (%d)", maxSkillZipEntries)
	}
	var skillFile *zip.File
	var declaredTotal uint64
	for _, entry := range archive.File {
		// ZIP paths always use forward slashes; reject Windows separators and drive paths too.
		if strings.ContainsAny(entry.Name, `\:`) || strings.HasPrefix(entry.Name, "/") || !filepath.IsLocal(filepath.FromSlash(entry.Name)) {
			return "", "", false, fmt.Errorf("invalid archive path: %s", entry.Name)
		}
		for _, part := range strings.Split(entry.Name, "/") {
			if part == ".." {
				return "", "", false, fmt.Errorf("invalid archive path: %s", entry.Name)
			}
		}
		mode := entry.Mode()
		if !mode.IsRegular() && !mode.IsDir() {
			return "", "", false, fmt.Errorf("unsupported archive entry: %s", entry.Name)
		}
		if mode.IsRegular() {
			if entry.UncompressedSize64 > maxSkillZipFileBytes {
				return "", "", false, fmt.Errorf("archive entry %s exceeds maximum file size (%d bytes)", entry.Name, maxSkillZipFileBytes)
			}
			if entry.UncompressedSize64 > maxSkillZipTotalBytes-declaredTotal {
				return "", "", false, fmt.Errorf("archive exceeds maximum total extracted size (%d bytes)", maxSkillZipTotalBytes)
			}
			declaredTotal += entry.UncompressedSize64
		}
		if path.Base(entry.Name) == "SKILL.md" {
			if skillFile != nil {
				return "", "", false, errors.New("archive must contain exactly one SKILL.md")
			}
			if !mode.IsRegular() {
				return "", "", false, errors.New("SKILL.md must be a regular file")
			}
			skillFile = entry
		}
	}
	if skillFile == nil {
		return "", "", false, errors.New("archive must contain exactly one SKILL.md")
	}
	root := path.Dir(skillFile.Name)
	if root != "." && (strings.Contains(root, "/") || root == "") {
		return "", "", false, errors.New("SKILL.md must be at the archive root or in a single top-level folder")
	}
	input, err := skillFile.Open()
	if err != nil {
		return "", "", false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(input, maxSkillZipFileBytes+1))
	if err := errors.Join(readErr, input.Close()); err != nil {
		return "", "", false, err
	}
	if len(data) > maxSkillZipFileBytes {
		return "", "", false, fmt.Errorf("SKILL.md exceeds maximum file size (%d bytes)", maxSkillZipFileBytes)
	}
	meta, _, err := Frontmatter(string(data))
	if err != nil {
		return "", "", false, err
	}
	name, description, err = validateSkillMeta(meta["name"], meta["description"])
	if err != nil {
		return "", "", false, err
	}
	return name, description, strings.EqualFold(meta["disable-model-invocation"], "true"), nil
}

func extractSkillZip(archive *zip.Reader, dstDir string) (name, description string, disableModelInvocation bool, err error) {
	name, description, disableModelInvocation, err = parseSkillZipMetadata(archive)
	if err != nil {
		return "", "", false, err
	}
	var root string
	for _, entry := range archive.File {
		if path.Base(entry.Name) == "SKILL.md" {
			root = path.Dir(entry.Name)
			break
		}
	}
	if err := os.MkdirAll(dstDir, 0700); err != nil {
		return "", "", false, err
	}
	var totalExtracted int64
	for _, entry := range archive.File {
		rel := entry.Name
		if root != "." {
			if !strings.HasPrefix(rel, root+"/") {
				continue
			}
			rel = strings.TrimPrefix(rel, root+"/")
		}
		if rel == "" {
			continue
		}
		target := filepath.Join(dstDir, filepath.FromSlash(rel))
		if checkRel, relErr := filepath.Rel(dstDir, target); relErr != nil || checkRel == ".." || strings.HasPrefix(checkRel, ".."+string(filepath.Separator)) {
			return "", "", false, fmt.Errorf("invalid archive extraction path: %s", entry.Name)
		}
		if entry.Mode().IsDir() {
			if err := os.MkdirAll(target, 0700); err != nil {
				return "", "", false, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return "", "", false, err
		}
		remaining := int64(maxSkillZipTotalBytes) - totalExtracted
		if remaining <= 0 {
			return "", "", false, fmt.Errorf("archive exceeds maximum total extracted size (%d bytes)", maxSkillZipTotalBytes)
		}
		limit := int64(maxSkillZipFileBytes)
		if remaining < limit {
			limit = remaining
		}
		input, err := entry.Open()
		if err != nil {
			return "", "", false, err
		}
		output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			_ = input.Close()
			return "", "", false, err
		}
		n, copyErr := io.Copy(output, io.LimitReader(input, limit+1))
		if closeErr := errors.Join(copyErr, output.Close(), input.Close()); closeErr != nil {
			return "", "", false, closeErr
		}
		if n > int64(maxSkillZipFileBytes) {
			return "", "", false, fmt.Errorf("archive entry %s exceeds maximum file size (%d bytes)", entry.Name, maxSkillZipFileBytes)
		}
		if totalExtracted+n > int64(maxSkillZipTotalBytes) {
			return "", "", false, fmt.Errorf("archive exceeds maximum total extracted size (%d bytes)", maxSkillZipTotalBytes)
		}
		totalExtracted += n
	}
	return name, description, disableModelInvocation, nil
}

// GetSkillContent returns the full Markdown source for a named code skill.
// Skill paths come only from CodeResources; callers cannot supply paths.
func (s *Service) GetSkillContent(projectID, name string) (string, error) {
	lookup := strings.TrimPrefix(strings.TrimSpace(name), "/")
	if lookup == "" {
		return "", fmt.Errorf("skill %q not found", name)
	}
	resources, err := s.CodeResources(projectID)
	if err != nil {
		return "", err
	}
	for _, skill := range resources.Skills {
		if !strings.EqualFold(skill.Name, lookup) {
			continue
		}
		data, err := os.ReadFile(skill.Path)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	return "", fmt.Errorf("skill %q not found", lookup)
}
