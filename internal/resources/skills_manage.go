package resources

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const skillMetaFileName = ".tangbao-meta.json"

type skillInstallMeta struct {
	SourceType    string `json:"sourceType,omitempty"` // "git" | "zip-url" | "raw-md" | "local-dir" | "local-zip"
	SourceURL     string `json:"sourceUrl,omitempty"`
	SourcePath    string `json:"sourcePath,omitempty"`
	GitHubOwner   string `json:"githubOwner,omitempty"`
	RepoURL       string `json:"repoUrl,omitempty"`
	Ref           string `json:"ref,omitempty"`
	Subdir        string `json:"subdir,omitempty"`
	CommitSHA     string `json:"commitSha,omitempty"`
	ETag          string `json:"etag,omitempty"`
	LastModified  string `json:"lastModified,omitempty"`
	RemoteSHA256  string `json:"remoteSha256,omitempty"`
	ContentSHA256 string `json:"contentSha256,omitempty"`
	InstalledAt   string `json:"installedAt,omitempty"`
	UpdatedAt     string `json:"updatedAt,omitempty"`
}

// ParseDisabledSkills extracts disabled skill names from settings["disabledSkills"],
// accepting both JSON-decoded []any and in-memory []string slices.
func ParseDisabledSkills(settings map[string]any) map[string]bool {
	disabled := map[string]bool{}
	if settings == nil {
		return disabled
	}
	switch values := settings["disabledSkills"].(type) {
	case []any:
		for _, value := range values {
			if name, ok := value.(string); ok {
				if trimmed := strings.TrimSpace(name); trimmed != "" {
					disabled[trimmed] = true
				}
			}
		}
	case []string:
		for _, name := range values {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				disabled[trimmed] = true
			}
		}
	}
	return disabled
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func computeSkillContentHash(skillDir string) (string, error) {
	absDir, err := filepath.Abs(skillDir)
	if err != nil {
		return "", err
	}
	var relFiles []string
	err = filepath.WalkDir(absDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == skillMetaFileName {
			return nil
		}
		rel, err := filepath.Rel(absDir, p)
		if err != nil {
			return err
		}
		relFiles = append(relFiles, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(relFiles)
	h := sha256.New()
	for _, rel := range relFiles {
		data, err := os.ReadFile(filepath.Join(absDir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		h.Write([]byte(rel))
		h.Write([]byte{0})
		h.Write(data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ExtractGitHubOwner extracts the repository owner from a GitHub or
// raw.githubusercontent.com URL, returning "" for non-GitHub URLs.
func ExtractGitHubOwner(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "github.com" && host != "www.github.com" && host != "raw.githubusercontent.com" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	owner := strings.TrimSpace(parts[0])
	switch strings.ToLower(owner) {
	case "", "orgs", "topics", "explore", "settings", "marketplace", "features", "sponsors", "about", "login", "signup", "search":
		return ""
	}
	for _, r := range owner {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
		default:
			return ""
		}
	}
	return owner
}

func readSkillMetaRecord(skillDir string) skillInstallMeta {
	if strings.TrimSpace(skillDir) == "" {
		return skillInstallMeta{}
	}
	data, err := os.ReadFile(filepath.Join(skillDir, skillMetaFileName))
	if err != nil {
		return skillInstallMeta{}
	}
	var m skillInstallMeta
	if json.Unmarshal(data, &m) != nil {
		return skillInstallMeta{}
	}
	return m
}

func writeSkillMetaRecord(skillDir string, m skillInstallMeta) {
	if strings.TrimSpace(skillDir) == "" {
		return
	}
	if m.GitHubOwner == "" && m.SourceURL != "" {
		m.GitHubOwner = ExtractGitHubOwner(m.SourceURL)
	}
	payload, err := json.MarshalIndent(m, "", "  ")
	if err == nil {
		_ = os.WriteFile(filepath.Join(skillDir, skillMetaFileName), payload, 0600)
	}
}

func readSkillMeta(skillDir string) (sourceURL, githubOwner string) {
	m := readSkillMetaRecord(skillDir)
	return strings.TrimSpace(m.SourceURL), strings.TrimSpace(m.GitHubOwner)
}

func writeSkillMeta(skillDir, sourceURL string) (string, string) {
	sourceURL = strings.TrimSpace(sourceURL)
	owner := ExtractGitHubOwner(sourceURL)
	if strings.TrimSpace(skillDir) == "" || sourceURL == "" {
		return sourceURL, owner
	}
	writeSkillMetaRecord(skillDir, skillInstallMeta{
		SourceURL:   sourceURL,
		GitHubOwner: owner,
	})
	return sourceURL, owner
}

// SkillDocument holds parsed frontmatter and body fields for editing a SKILL.md file.
type SkillDocument struct {
	Name                   string
	Description            string
	Body                   string
	DisableModelInvocation bool
	Raw                    string
}

func validateSkillMeta(name, description string) (string, string, error) {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if len(name) > 64 || !skillNamePattern.MatchString(name) {
		return "", "", errors.New("skill name must be at most 64 lowercase letters, digits or single hyphens between segments")
	}
	if description == "" {
		return "", "", errors.New("skill description required")
	}
	return name, description, nil
}

func (s *Service) skillsRoot(scope, targetID string) (string, error) {
	switch scope {
	case "global":
		if strings.TrimSpace(s.Dir) == "" {
			return "", errors.New("state directory unavailable")
		}
		return filepath.Abs(filepath.Join(s.Dir, "skills"))
	case "project":
		if s.ResolveProjectPath == nil {
			return "", errors.New("project path resolver unavailable")
		}
		root, err := s.ResolveProjectPath(targetID)
		if err != nil {
			return "", err
		}
		return filepath.Abs(filepath.Join(root, ".tangbao", "skills"))
	case "companion":
		slug := strings.TrimSpace(targetID)
		if slug == "" || strings.ContainsAny(slug, `/\`) || slug == "." || slug == ".." {
			return "", errors.New("invalid companion slug")
		}
		if strings.TrimSpace(s.Dir) == "" {
			return "", errors.New("state directory unavailable")
		}
		return filepath.Abs(filepath.Join(s.Dir, "companions", slug, "skills"))
	default:
		return "", errors.New("skill scope must be global, project, or companion")
	}
}

// ReadSkillDocument loads a SKILL.md document from an existing path for editing.
func ReadSkillDocument(skillPath string) (SkillDocument, error) {
	data, err := os.ReadFile(skillPath)
	if err != nil {
		return SkillDocument{}, err
	}
	raw := string(data)
	meta, body, err := Frontmatter(raw)
	if err != nil {
		return SkillDocument{}, err
	}
	return SkillDocument{
		Name:                   strings.TrimSpace(meta["name"]),
		Description:            strings.TrimSpace(meta["description"]),
		Body:                   strings.TrimSpace(body),
		DisableModelInvocation: strings.EqualFold(meta["disable-model-invocation"], "true"),
		Raw:                    raw,
	}, nil
}

// FormatSkillMarkdown builds normalized SKILL.md content from metadata and body.
func FormatSkillMarkdown(name, description, body string) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: ")
	b.WriteString(strings.TrimSpace(name))
	b.WriteByte('\n')
	b.WriteString("description: ")
	b.WriteString(strconv.Quote(strings.TrimSpace(description)))
	b.WriteByte('\n')
	b.WriteString("---\n\n")
	trimmedBody := strings.TrimSpace(body)
	if trimmedBody != "" {
		b.WriteString(trimmedBody)
		b.WriteByte('\n')
	}
	return b.String()
}

// SaveSkill creates or updates a skill folder and SKILL.md inside the target scope.
func (s *Service) SaveSkill(scope, targetID, name, description, body string, overwrite bool) (CodeSkill, error) {
	if s.Settings == nil {
		return CodeSkill{}, errors.New("state service unavailable")
	}
	validName, validDesc, err := validateSkillMeta(name, description)
	if err != nil {
		return CodeSkill{}, err
	}
	skillsDir, err := s.skillsRoot(scope, targetID)
	if err != nil {
		return CodeSkill{}, err
	}
	if err := os.MkdirAll(skillsDir, 0700); err != nil {
		return CodeSkill{}, err
	}
	dir := filepath.Join(skillsDir, validName)
	skillFile := filepath.Join(dir, "SKILL.md")
	if !overwrite {
		if _, err := os.Stat(dir); err == nil {
			return CodeSkill{}, fmt.Errorf("skill %q already exists", validName)
		} else if !errors.Is(err, os.ErrNotExist) {
			return CodeSkill{}, err
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return CodeSkill{}, err
	}
	content := FormatSkillMarkdown(validName, validDesc, body)
	if err := os.WriteFile(skillFile, []byte(content), 0600); err != nil {
		return CodeSkill{}, err
	}
	return CodeSkill{
		Name:        validName,
		Description: validDesc,
		Path:        skillFile,
		Dir:         dir,
		Source:      scope,
	}, nil
}

// DeleteSkill removes an installed skill directory after verifying it resides under Service.Dir or a valid SKILL.md parent.
func (s *Service) DeleteSkill(skillPath string) error {
	dir, err := s.validateManagedSkillPath(skillPath)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func (s *Service) validateManagedSkillPath(skillPath string) (string, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return "", errors.New("skill path is outside managed skill directories")
	}
	baseAbs, err := filepath.Abs(filepath.Clean(s.Dir))
	if err != nil {
		return "", err
	}
	baseReal, err := filepath.EvalSymlinks(baseAbs)
	if err != nil {
		return "", fmt.Errorf("resolve managed skill root: %w", err)
	}
	clean, err := filepath.Abs(filepath.Clean(skillPath))
	if err != nil {
		return "", err
	}
	if filepath.Base(clean) != "SKILL.md" {
		return "", errors.New("target path must be a SKILL.md file")
	}
	dir := filepath.Dir(clean)

	rel, relErr := filepath.Rel(baseAbs, dir)
	if relErr != nil {
		return "", errors.New("skill path is outside managed skill directories")
	}
	if !isManagedSkillRelSegments(rel) {
		return "", errors.New("skill path is outside managed skill directories")
	}

	// Verify every path segment from s.Dir down to SKILL.md is a real (non-symlink)
	// directory/file so NTFS junctions or symlinks cannot hijack deletion or updates.
	cur := baseAbs
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		info, lerr := os.Lstat(cur)
		if lerr != nil {
			return "", lerr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("symlinks are not allowed in managed skill paths")
		}
		if !info.IsDir() {
			return "", errors.New("skill path parent is not a directory")
		}
	}
	fileInfo, lerr := os.Lstat(clean)
	if lerr != nil {
		return "", lerr
	}
	if fileInfo.Mode()&os.ModeSymlink != 0 || !fileInfo.Mode().IsRegular() {
		return "", errors.New("SKILL.md must be a regular non-symlink file")
	}

	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	realFile, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", err
	}
	if !sameCleanSkillPath(filepath.Dir(realFile), realDir) {
		return "", errors.New("skill path resolved outside its directory")
	}
	realRel, realRelErr := filepath.Rel(baseReal, realDir)
	if realRelErr != nil || !isManagedSkillRelSegments(realRel) {
		return "", errors.New("skill path escapes managed skill directories")
	}
	return dir, nil
}

func isManagedSkillRelSegments(rel string) bool {
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false
		}
	}
	// Global skill: skills/<name>
	if len(parts) == 2 && parts[0] == "skills" {
		return true
	}
	// Legacy companion skill: companions/<slug>/skills/<name>
	if len(parts) == 4 && parts[0] == "companions" && parts[2] == "skills" {
		return true
	}
	return false
}

func sameCleanSkillPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// PromoteCompanionSkillToGlobal moves a legacy companion-scoped skill directory into the global skills folder
// so its Companion equip scope can be adjusted dynamically across any Companions.
func (s *Service) PromoteCompanionSkillToGlobal(skillPath string) (CodeSkill, error) {
	srcDir, err := s.validateManagedSkillPath(skillPath)
	if err != nil {
		return CodeSkill{}, err
	}
	doc, err := ReadSkillDocument(filepath.Join(srcDir, "SKILL.md"))
	if err != nil {
		return CodeSkill{}, err
	}
	name, desc, err := validateSkillMeta(doc.Name, doc.Description)
	if err != nil {
		return CodeSkill{}, err
	}
	globalRoot, err := s.skillsRoot("global", "")
	if err != nil {
		return CodeSkill{}, err
	}
	if err := os.MkdirAll(globalRoot, 0700); err != nil {
		return CodeSkill{}, err
	}
	dstDir := filepath.Join(globalRoot, name)
	if filepath.Clean(srcDir) == filepath.Clean(dstDir) {
		return CodeSkill{
			Name:                   name,
			Description:            desc,
			Path:                   filepath.Join(dstDir, "SKILL.md"),
			Dir:                    dstDir,
			Source:                 "global",
			DisableModelInvocation: doc.DisableModelInvocation,
		}, nil
	}
	if _, err := os.Stat(dstDir); err == nil {
		return CodeSkill{}, fmt.Errorf("global skill %q already exists", name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return CodeSkill{}, err
	}
	if err := copyDirFiltered(srcDir, dstDir); err != nil {
		_ = os.RemoveAll(dstDir)
		return CodeSkill{}, err
	}
	_ = os.RemoveAll(srcDir)
	metaRec := readSkillMetaRecord(dstDir)
	return CodeSkill{
		Name:                   name,
		Description:            desc,
		Path:                   filepath.Join(dstDir, "SKILL.md"),
		Dir:                    dstDir,
		Source:                 "global",
		SourceType:             metaRec.SourceType,
		SourceURL:              metaRec.SourceURL,
		SourcePath:             metaRec.SourcePath,
		GitHubOwner:            metaRec.GitHubOwner,
		CommitSHA:              metaRec.CommitSHA,
		UpdatedAt:              metaRec.UpdatedAt,
		DisableModelInvocation: doc.DisableModelInvocation,
	}, nil
}

func copyDirFiltered(absSrc, dstDir string) error {
	if err := os.Mkdir(dstDir, 0700); err != nil {
		return err
	}
	copyErr := filepath.WalkDir(absSrc, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(absSrc, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		// Skip .git metadata when importing cloned repositories or checked-out folders.
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsupported symlink entry: %s", rel)
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported non-regular entry: %s", rel)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			_ = in.Close()
			return err
		}
		_, cpErr := io.Copy(out, in)
		return errors.Join(cpErr, out.Close(), in.Close())
	})
	if copyErr != nil {
		_ = os.RemoveAll(dstDir)
	}
	return copyErr
}

// ImportSkillDir imports a local skill folder containing SKILL.md without overwriting an existing skill.
func (s *Service) ImportSkillDir(scope, targetID, srcDir string) (CodeSkill, error) {
	return s.importSkillDir(scope, targetID, srcDir, true)
}

func (s *Service) importSkillDir(scope, targetID, srcDir string, recordLocalMeta bool) (CodeSkill, error) {
	if s.Settings == nil {
		return CodeSkill{}, errors.New("state service unavailable")
	}
	absSrc, err := filepath.Abs(strings.TrimSpace(srcDir))
	if err != nil {
		return CodeSkill{}, err
	}
	info, err := os.Stat(absSrc)
	if err != nil {
		return CodeSkill{}, err
	}
	if !info.IsDir() {
		return CodeSkill{}, errors.New("skill source must be a directory")
	}
	doc, err := ReadSkillDocument(filepath.Join(absSrc, "SKILL.md"))
	if err != nil {
		return CodeSkill{}, fmt.Errorf("read SKILL.md: %w", err)
	}
	name, desc, err := validateSkillMeta(doc.Name, doc.Description)
	if err != nil {
		return CodeSkill{}, err
	}
	skillsDir, err := s.skillsRoot(scope, targetID)
	if err != nil {
		return CodeSkill{}, err
	}
	if err := os.MkdirAll(skillsDir, 0700); err != nil {
		return CodeSkill{}, err
	}
	dstDir := filepath.Join(skillsDir, name)
	if err := copyDirFiltered(absSrc, dstDir); err != nil {
		if errors.Is(err, os.ErrExist) {
			return CodeSkill{}, fmt.Errorf("import skill %q: %w", name, err)
		}
		return CodeSkill{}, err
	}
	sk := CodeSkill{
		Name:                   name,
		Description:            desc,
		Path:                   filepath.Join(dstDir, "SKILL.md"),
		Dir:                    dstDir,
		Source:                 scope,
		OwnerCompanion:             targetID,
		DisableModelInvocation: doc.DisableModelInvocation,
	}
	if recordLocalMeta {
		contentHash, _ := computeSkillContentHash(dstDir)
		now := nowRFC3339()
		m := skillInstallMeta{
			SourceType:    "local-dir",
			SourcePath:    absSrc,
			RemoteSHA256:  contentHash,
			ContentSHA256: contentHash,
			InstalledAt:   now,
			UpdatedAt:     now,
		}
		writeSkillMetaRecord(dstDir, m)
		sk.SourceType = m.SourceType
		sk.SourcePath = m.SourcePath
		sk.UpdatedAt = m.UpdatedAt
	}
	return sk, nil
}

// ImportSkillFromURL installs a skill from a remote .zip URL, raw SKILL.md URL, or Git repository URL.
func (s *Service) ImportSkillFromURL(ctx context.Context, scope, targetID, rawURL string, fetchBytes func(context.Context, string) ([]byte, error)) (CodeSkill, error) {
	trimmed := strings.TrimSpace(rawURL)
	sk, metaRec, err := s.importSkillFromURL(ctx, scope, targetID, trimmed, fetchBytes)
	if err != nil {
		return CodeSkill{}, err
	}
	now := nowRFC3339()
	metaRec.SourceURL = trimmed
	metaRec.GitHubOwner = ExtractGitHubOwner(trimmed)
	if contentHash, hashErr := computeSkillContentHash(sk.Dir); hashErr == nil {
		metaRec.ContentSHA256 = contentHash
	}
	metaRec.InstalledAt = now
	metaRec.UpdatedAt = now
	writeSkillMetaRecord(sk.Dir, metaRec)
	sk.SourceType = metaRec.SourceType
	sk.SourceURL = metaRec.SourceURL
	sk.GitHubOwner = metaRec.GitHubOwner
	sk.CommitSHA = metaRec.CommitSHA
	sk.UpdatedAt = metaRec.UpdatedAt
	return sk, nil
}

func (s *Service) importSkillFromURL(ctx context.Context, scope, targetID, trimmed string, fetchBytes func(context.Context, string) ([]byte, error)) (CodeSkill, skillInstallMeta, error) {
	if trimmed == "" {
		return CodeSkill{}, skillInstallMeta{}, errors.New("URL is required")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return CodeSkill{}, skillInstallMeta{}, errors.New("invalid http(s) URL")
	}

	// Support direct ZIP archive download.
	if strings.HasSuffix(strings.ToLower(parsed.Path), ".zip") {
		if fetchBytes == nil {
			return CodeSkill{}, skillInstallMeta{}, errors.New("HTTP download transport unavailable")
		}
		data, err := fetchBytes(ctx, trimmed)
		if err != nil {
			return CodeSkill{}, skillInstallMeta{}, err
		}
		sk, err := s.importSkillZipBytes(scope, targetID, data)
		if err != nil {
			return CodeSkill{}, skillInstallMeta{}, err
		}
		return sk, skillInstallMeta{
			SourceType:   "zip-url",
			RemoteSHA256: sha256Hex(data),
		}, nil
	}

	// Support raw Markdown SKILL.md links (also converting GitHub /blob/ links to raw).
	if strings.HasSuffix(strings.ToLower(parsed.Path), ".md") {
		if fetchBytes == nil {
			return CodeSkill{}, skillInstallMeta{}, errors.New("HTTP download transport unavailable")
		}
		rawTarget := normalizeRawMarkdownURL(trimmed)
		data, err := fetchBytes(ctx, rawTarget)
		if err != nil {
			return CodeSkill{}, skillInstallMeta{}, err
		}
		// Detect ZIP payload even when extension was omitted or redirected.
		if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
			sk, err := s.importSkillZipBytes(scope, targetID, data)
			if err != nil {
				return CodeSkill{}, skillInstallMeta{}, err
			}
			return sk, skillInstallMeta{
				SourceType:   "zip-url",
				RemoteSHA256: sha256Hex(data),
			}, nil
		}
		meta, body, err := Frontmatter(string(data))
		if err != nil {
			return CodeSkill{}, skillInstallMeta{}, err
		}
		sk, err := s.SaveSkill(scope, targetID, meta["name"], meta["description"], body, false)
		if err != nil {
			return CodeSkill{}, skillInstallMeta{}, err
		}
		return sk, skillInstallMeta{
			SourceType:   "raw-md",
			RemoteSHA256: sha256Hex(data),
		}, nil
	}

	// Otherwise try shallow git clone (supports https://host/owner/repo[.git] and GitHub /tree/<branch>/<subdir>).
	repoURL, ref, subdir := splitGitRepoRefAndSubdir(trimmed)
	if err := validateSkillSubdir(subdir); err != nil {
		return CodeSkill{}, skillInstallMeta{}, err
	}
	tmpDir, err := os.MkdirTemp("", "tangbao-skill-git-*")
	if err != nil {
		return CodeSkill{}, skillInstallMeta{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if err := gitShallowClone(ctx, repoURL, ref, tmpDir); err != nil {
		return CodeSkill{}, skillInstallMeta{}, err
	}
	commitSHA := gitHeadSHA(ctx, tmpDir)
	if ref == "" {
		ref = gitCurrentRef(ctx, tmpDir)
	}

	var sk CodeSkill
	resolvedSubdir := subdir
	if subdir != "" {
		candidate := filepath.Join(tmpDir, filepath.FromSlash(subdir))
		if _, err := os.Stat(filepath.Join(candidate, "SKILL.md")); err == nil {
			sk, err = s.importSkillDir(scope, targetID, candidate, false)
			if err != nil {
				return CodeSkill{}, skillInstallMeta{}, err
			}
		} else {
			return CodeSkill{}, skillInstallMeta{}, fmt.Errorf("SKILL.md not found in subdirectory %q", subdir)
		}
	} else if _, err := os.Stat(filepath.Join(tmpDir, "SKILL.md")); err == nil {
		sk, err = s.importSkillDir(scope, targetID, tmpDir, false)
		if err != nil {
			return CodeSkill{}, skillInstallMeta{}, err
		}
	} else {
		var skillDirs []string
		_ = filepath.WalkDir(tmpDir, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() && d.Name() == ".git" {
				return filepath.SkipDir
			}
			if !d.IsDir() && d.Name() == "SKILL.md" {
				skillDirs = append(skillDirs, filepath.Dir(p))
			}
			return nil
		})
		if len(skillDirs) == 1 {
			if rel, relErr := filepath.Rel(tmpDir, skillDirs[0]); relErr == nil && rel != "." {
				resolvedSubdir = filepath.ToSlash(rel)
			}
			sk, err = s.importSkillDir(scope, targetID, skillDirs[0], false)
			if err != nil {
				return CodeSkill{}, skillInstallMeta{}, err
			}
		} else if len(skillDirs) > 1 {
			return CodeSkill{}, skillInstallMeta{}, fmt.Errorf("repository contains %d SKILL.md files; specify a /tree/<branch>/<subdir> URL", len(skillDirs))
		} else {
			return CodeSkill{}, skillInstallMeta{}, errors.New("no SKILL.md found in repository")
		}
	}
	return sk, skillInstallMeta{
		SourceType: "git",
		RepoURL:    repoURL,
		Ref:        ref,
		Subdir:     resolvedSubdir,
		CommitSHA:  commitSHA,
	}, nil
}

func hasControlOrNulSkill(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func validateGitRepoURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" || strings.HasPrefix(u, "-") || hasControlOrNulSkill(u) || strings.ContainsAny(u, " \t") {
		return "", fmt.Errorf("invalid git repository URL %q", raw)
	}
	// Reject git remote helper syntax (e.g. ext::, fd::, git::) before any scheme check.
	if idx := strings.Index(u, "::"); idx >= 0 {
		schemeIdx := strings.Index(u, "://")
		if schemeIdx < 0 || idx < schemeIdx {
			return "", fmt.Errorf("disallowed git remote helper in URL %q", raw)
		}
	}
	if strings.HasPrefix(u, "git@") {
		rest := strings.TrimPrefix(u, "git@")
		host, pathPart, ok := strings.Cut(rest, ":")
		if !ok || host == "" || pathPart == "" || strings.HasPrefix(host, "-") || strings.HasPrefix(pathPart, "-") ||
			strings.ContainsAny(host, `/\?#`) {
			return "", fmt.Errorf("invalid git SCP URL %q", raw)
		}
		return u, nil
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" || strings.HasPrefix(parsed.Host, "-") {
		return "", fmt.Errorf("invalid git repository URL %q", raw)
	}
	switch parsed.Scheme {
	case "https", "http", "ssh":
		return u, nil
	default:
		return "", fmt.Errorf("disallowed git URL scheme %q (must be https, http, ssh, or git@host:path)", parsed.Scheme)
	}
}

func validateGitRef(ref string) (string, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return "", nil
	}
	if strings.HasPrefix(trimmed, "-") || hasControlOrNulSkill(trimmed) ||
		strings.ContainsAny(trimmed, " \t") || strings.Contains(trimmed, "..") || strings.Contains(trimmed, "@{") {
		return "", fmt.Errorf("invalid git ref %q", ref)
	}
	return trimmed, nil
}

func validateSkillSubdir(subdir string) error {
	if strings.TrimSpace(subdir) == "" {
		return nil
	}
	if strings.ContainsAny(subdir, `\:`) || strings.HasPrefix(subdir, "/") || !filepath.IsLocal(filepath.FromSlash(subdir)) {
		return fmt.Errorf("invalid skill subdirectory %q", subdir)
	}
	for _, part := range strings.Split(subdir, "/") {
		if part == ".." {
			return fmt.Errorf("invalid skill subdirectory %q", subdir)
		}
	}
	return nil
}

func gitSkillEnv() []string {
	env := os.Environ()
	env = setSkillEnvVar(env, "LC_ALL", "C")
	env = setSkillEnvVar(env, "LANG", "C")
	env = setSkillEnvVar(env, "LANGUAGE", "C")
	return env
}

func setSkillEnvVar(base []string, key, value string) []string {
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

func gitShallowClone(ctx context.Context, repoURL, ref, dstDir string) error {
	cleanURL, err := validateGitRepoURL(repoURL)
	if err != nil {
		return err
	}
	cleanRef, err := validateGitRef(ref)
	if err != nil {
		return err
	}
	cleanDst := strings.TrimSpace(dstDir)
	if cleanDst == "" || strings.HasPrefix(cleanDst, "-") || hasControlOrNulSkill(cleanDst) {
		return fmt.Errorf("invalid clone target directory %q", dstDir)
	}
	args := []string{"clone", "--depth", "1"}
	if cleanRef != "" {
		args = append(args, "--branch", cleanRef)
	}
	args = append(args, "--", cleanURL, cleanDst)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = gitSkillEnv()
	hideCommandWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return fmt.Errorf("git clone failed: %s", detail)
		}
		return fmt.Errorf("git clone failed: %w", err)
	}
	return nil
}

func gitHeadSHA(ctx context.Context, repoDir string) string {
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "HEAD")
	cmd.Env = gitSkillEnv()
	hideCommandWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func gitCurrentRef(ctx context.Context, repoDir string) string {
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Env = gitSkillEnv()
	hideCommandWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	ref := strings.TrimSpace(string(out))
	if ref == "HEAD" {
		return ""
	}
	return ref
}

func (s *Service) importSkillZipBytes(scope, targetID string, data []byte) (CodeSkill, error) {
	tmpFile, err := os.CreateTemp("", "tangbao-skill-*.zip")
	if err != nil {
		return CodeSkill{}, err
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return CodeSkill{}, err
	}
	if err := tmpFile.Close(); err != nil {
		return CodeSkill{}, err
	}
	return s.importSkillArchive(targetID, scope, tmpPath, false)
}

func normalizeSkillLookup(name string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "/"))
}

// FilterCodeResources returns a copy of CodeResourceSet excluding the named disabled skills.
func FilterCodeResources(res CodeResourceSet, disabledSkills []string) CodeResourceSet {
	if len(disabledSkills) == 0 {
		return res
	}
	blocked := make(map[string]bool, len(disabledSkills))
	for _, name := range disabledSkills {
		if trimmed := normalizeSkillLookup(name); trimmed != "" {
			blocked[strings.ToLower(trimmed)] = true
		}
	}
	if len(blocked) == 0 {
		return res
	}
	out := res
	filtered := make([]CodeSkill, 0, len(res.Skills))
	for _, skill := range res.Skills {
		if blocked[strings.ToLower(skill.Name)] {
			continue
		}
		filtered = append(filtered, skill)
	}
	out.Skills = filtered
	return out
}

// GetSkillContentForCompanion returns SKILL.md content for an enabled skill available to the given Companion.
// Companion skill enablement is governed solely by per-companion disabledSkills (not legacy global disabledSkills).
func (s *Service) GetSkillContentForCompanion(projectID, companionSlug, name string, disabledSkills []string) (string, string, error) {
	lookup := normalizeSkillLookup(name)
	if lookup == "" {
		return "", "", fmt.Errorf("skill %q not found", name)
	}
	resources, err := s.CodeResourcesForCompanion(projectID, companionSlug)
	if err != nil {
		return "", "", err
	}
	var matched *CodeSkill
	for i := range resources.Skills {
		if strings.EqualFold(resources.Skills[i].Name, lookup) {
			matched = &resources.Skills[i]
			break
		}
	}
	if matched == nil {
		return "", "", fmt.Errorf("skill %q not found", lookup)
	}
	for _, disabledName := range disabledSkills {
		if normalized := normalizeSkillLookup(disabledName); normalized != "" && strings.EqualFold(normalized, matched.Name) {
			return "", "", fmt.Errorf("skill %q is disabled for this companion", matched.Name)
		}
	}
	data, err := os.ReadFile(matched.Path)
	if err != nil {
		return "", "", err
	}
	return string(data), matched.Path, nil
}

func normalizeRawMarkdownURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if strings.EqualFold(u.Host, "github.com") {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 5 && parts[2] == "blob" {
			u.Host = "raw.githubusercontent.com"
			u.Path = "/" + parts[0] + "/" + parts[1] + "/" + strings.Join(parts[3:], "/")
			return u.String()
		}
	}
	return raw
}

func splitGitRepoRefAndSubdir(raw string) (repoURL, ref, subdir string) {
	u, err := url.Parse(raw)
	if err != nil {
		return raw, "", ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if strings.EqualFold(u.Host, "github.com") && len(parts) >= 4 && parts[2] == "tree" {
		repo := fmt.Sprintf("%s://%s/%s/%s.git", u.Scheme, u.Host, parts[0], parts[1])
		ref = parts[3]
		if len(parts) > 4 {
			subdir = strings.Join(parts[4:], "/")
		}
		return repo, ref, subdir
	}
	return raw, "", ""
}

func splitGitRepoAndSubdir(raw string) (string, string) {
	repo, _, subdir := splitGitRepoRefAndSubdir(raw)
	return repo, subdir
}
