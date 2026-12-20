package tangma

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"tangbao/internal/events"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/provider"
	"tangbao/internal/resources"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tools"
)

// CompanionAvatar is presentation metadata stored with the persona.
type CompanionAvatar struct {
	Shape string
	Glyph string
	Color string
}

// CompanionCapabilities controls which capability domains a Companion may invoke.
// Its zero value represents the safe default (ComputerControl off; WebAccess,
// ShellExec, and LocalOpen enabled). Tool execution still follows PermissionMode.
type CompanionCapabilities struct {
	ComputerControl  bool // 电脑操控：截屏、键鼠、窗口操控（默认关闭）
	DisableWebAccess bool // 禁用联网与网页检索（默认开启）
	DisableShellExec bool // 禁用终端命令执行（默认开启）
	DisableLocalOpen bool // 禁用本地文件与外部应用打开（默认开启）
}

// AllowWebAccess reports whether web access & search is enabled for this Companion.
func (c CompanionCapabilities) AllowWebAccess() bool { return !c.DisableWebAccess }

// AllowShellExec reports whether local shell execution is enabled for this Companion.
func (c CompanionCapabilities) AllowShellExec() bool { return !c.DisableShellExec }

// AllowLocalOpen reports whether opening local files/apps is enabled for this Companion.
func (c CompanionCapabilities) AllowLocalOpen() bool { return !c.DisableLocalOpen }

// DefaultCompanionCapabilities returns the safe default capability set for a Companion.
func DefaultCompanionCapabilities() CompanionCapabilities {
	return CompanionCapabilities{}
}

type CompanionSpec struct {
	Avatar             CompanionAvatar
	Slug               string
	Name               string
	ProviderID         string
	Model              string
	ReasoningEffort    string
	ReasoningEffortSet bool
	PermissionMode     indexdb.PermissionMode
	Capabilities       CompanionCapabilities
	WorkspaceRoots     []string
	DisabledSkills     []string
	Persona            string
}

var slugPattern = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,63}$")

func validCompanionSlug(slug string) bool {
	return slugPattern.MatchString(slug) && filepath.IsLocal(slug)
}

// IsBuiltinCompanion is in companion_default.go. DeleteCompanion removes a user-created Companion directory.
func DeleteCompanion(dir, slug string) error {
	return DeleteCompanionWithGrantCleanup(context.Background(), dir, slug, nil)
}

// DeleteCompanionWithGrantCleanup validates the Companion slug, deletes its persisted
// grant FIRST (failing closed if DB cleanup fails), and only then removes the
// Companion directory on disk so a recreated Companion can never inherit orphan grants.
func DeleteCompanionWithGrantCleanup(ctx context.Context, dir, slug string, deleteGrant func(context.Context, string) error) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("data directory is required")
	}
	if IsBuiltinCompanion(slug) {
		return errors.New("built-in Companion cannot be deleted")
	}
	if !validCompanionSlug(slug) {
		return errors.New("invalid Companion slug")
	}
	if deleteGrant != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		if err := deleteGrant(ctx, slug); err != nil {
			return fmt.Errorf("delete companion grant: %w", err)
		}
	}
	return os.RemoveAll(filepath.Join(dir, "companions", slug))
}

// DeleteCompanion deletes the Companion's persisted grant in index.db first and only
// removes its directory on disk if DB cleanup succeeds.
func (s *Service) DeleteCompanion(ctx context.Context, slug string) error {
	var deleteGrant func(context.Context, string) error
	if s.Deps.Index != nil {
		deleteGrant = func(c context.Context, key string) error {
			s.grantMu.Lock()
			defer s.grantMu.Unlock()
			return s.Deps.Index.DeleteGrant(c, key)
		}
	}
	return DeleteCompanionWithGrantCleanup(ctx, s.Deps.StateDir, slug, deleteGrant)
}

func MainTabID(companion string) (string, error) {
	if !validCompanionSlug(companion) {
		return "", errors.New("invalid Companion slug")
	}
	return "companion:" + companion + ":main", nil
}

func companionChat(tabID string) (companion, chat string, err error) {
	if !strings.HasPrefix(tabID, "companion:") {
		return "", "", nil
	}
	parts := strings.Split(tabID, ":")
	if len(parts) != 3 || !validCompanionSlug(parts[1]) ||
		(parts[2] != "main" && (!strings.HasPrefix(parts[2], "side-") || !validCompanionSlug(parts[2]) || parts[2] == "side-")) {
		return "", "", errors.New("invalid Companion chat reference")
	}
	return parts[1], parts[2], nil
}

func LoadCompanionSpec(slug, data string) (CompanionSpec, error) {
	if !validCompanionSlug(slug) {
		return CompanionSpec{}, errors.New("invalid Companion slug")
	}
	meta, body, err := splitPersona(data)
	if err != nil {
		return CompanionSpec{}, err
	}
	rawEffort, hasEffort := meta["reasoning_effort"]
	spec := CompanionSpec{
		Avatar:             CompanionAvatar{Shape: meta["avatar_shape"], Glyph: meta["avatar_glyph"], Color: meta["avatar_color"]},
		Slug:               slug,
		Name:               meta["name"],
		ProviderID:         meta["provider_id"],
		Model:              meta["model"],
		ReasoningEffort:    provider.NormalizeReasoningEffort(rawEffort),
		ReasoningEffortSet: hasEffort,
		PermissionMode:     indexdb.PermissionMode(meta["permission_mode"]),
		Capabilities:       parseCompanionCapabilities(meta),
		Persona:            body,
	}
	if spec.PermissionMode == "" {
		spec.PermissionMode = indexdb.Ask
	}
	switch spec.PermissionMode {
	case indexdb.Ask, indexdb.AcceptEdits, indexdb.BypassPermissions:
	default:
		return CompanionSpec{}, fmt.Errorf("invalid permission_mode %q", spec.PermissionMode)
	}
	var errList error
	spec.WorkspaceRoots, errList = parseYAMLStringSequence(data, meta, "workspace_roots", "workspace root is empty")
	if errList != nil {
		return CompanionSpec{}, errList
	}
	spec.DisabledSkills, errList = parseYAMLStringSequence(data, meta, "disabled_skills", "disabled skill is empty")
	if errList != nil {
		return CompanionSpec{}, errList
	}
	return spec, nil
}

func splitPersona(data string) (map[string]string, string, error) {
	return resources.Frontmatter(strings.TrimPrefix(data, "\ufeff"))
}

func parseCompanionCapabilities(meta map[string]string) CompanionCapabilities {
	caps := DefaultCompanionCapabilities()
	parseBool := func(key string, fallback bool) bool {
		raw, ok := meta[key]
		if !ok {
			return fallback
		}
		v, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return fallback
		}
		return v
	}
	caps.ComputerControl = parseBool("cap_computer_control", false)
	caps.DisableWebAccess = !parseBool("cap_web_access", true)
	caps.DisableShellExec = !parseBool("cap_shell_exec", true)
	caps.DisableLocalOpen = !parseBool("cap_local_open", true)
	return caps
}

// FormatCompanionPersona serializes a CompanionSpec back into persona.md frontmatter + body.
func FormatCompanionPersona(spec CompanionSpec) (string, error) {
	mode := spec.PermissionMode
	if mode == "" {
		mode = indexdb.Ask
	}
	var b strings.Builder
	b.WriteString("---\n")
	if name := strings.TrimSpace(spec.Name); name != "" {
		b.WriteString("name: ")
		b.WriteString(strconv.Quote(name))
		b.WriteByte('\n')
	}
	for _, field := range []struct{ key, value string }{
		{"avatar_shape", spec.Avatar.Shape},
		{"avatar_glyph", spec.Avatar.Glyph},
		{"avatar_color", spec.Avatar.Color},
	} {
		if field.value != "" {
			fmt.Fprintf(&b, "%s: %s\n", field.key, strconv.Quote(field.value))
		}
	}
	if pid := strings.TrimSpace(spec.ProviderID); pid != "" {
		b.WriteString("provider_id: ")
		b.WriteString(strconv.Quote(pid))
		b.WriteByte('\n')
	}
	if model := strings.TrimSpace(spec.Model); model != "" {
		b.WriteString("model: ")
		b.WriteString(strconv.Quote(model))
		b.WriteByte('\n')
	}
	if effort := provider.NormalizeReasoningEffort(spec.ReasoningEffort); effort != "" {
		b.WriteString("reasoning_effort: ")
		b.WriteString(strconv.Quote(effort))
		b.WriteByte('\n')
	} else if spec.ReasoningEffortSet {
		b.WriteString("reasoning_effort: \"default\"\n")
	}
	b.WriteString("permission_mode: ")
	b.WriteString(string(mode))
	b.WriteByte('\n')

	if spec.Capabilities.ComputerControl {
		fmt.Fprintf(&b, "cap_computer_control: %t\n", true)
	}
	if spec.Capabilities.DisableWebAccess {
		fmt.Fprintf(&b, "cap_web_access: %t\n", false)
	}
	if spec.Capabilities.DisableShellExec {
		fmt.Fprintf(&b, "cap_shell_exec: %t\n", false)
	}
	if spec.Capabilities.DisableLocalOpen {
		fmt.Fprintf(&b, "cap_local_open: %t\n", false)
	}

	writeYAMLStringSequence(&b, "workspace_roots", spec.WorkspaceRoots)
	writeYAMLStringSequence(&b, "disabled_skills", spec.DisabledSkills)
	b.WriteString("---\n")
	if spec.Persona != "" {
		b.WriteString(spec.Persona)
		if !strings.HasSuffix(spec.Persona, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

func parseYAMLStringSequence(data string, meta map[string]string, key, emptyErr string) ([]string, error) {
	value, exists := meta[key]
	if !exists {
		return nil, nil
	}
	var entries []string
	if value == "" {
		prefix := key + ":"
		for line := range strings.SplitSeq(strings.ReplaceAll(data, "\r\n", "\n"), "\n") {
			if strings.HasPrefix(line, prefix) {
				entries = blockYAMLSequence(data[strings.Index(data, line)+len(line):])
				break
			}
		}
	} else {
		list, ok := strings.CutPrefix(value, "[")
		list, closed := strings.CutSuffix(list, "]")
		if !ok || !closed {
			return nil, fmt.Errorf("%s must be a YAML sequence", key)
		}
		if strings.TrimSpace(list) != "" {
			entries = flowYAMLSequence(list)
		}
	}
	var out []string
	for _, entry := range entries {
		raw := "value: " + strings.TrimSpace(entry)
		parsed, _, err := resources.Frontmatter("---\n" + raw + "\n---")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		v := parsed["value"]
		if v == "" {
			return nil, errors.New(emptyErr)
		}
		out = append(out, v)
	}
	return out, nil
}

func writeYAMLStringSequence(b *strings.Builder, key string, items []string) {
	if len(items) == 0 {
		return
	}
	b.WriteString(key)
	b.WriteString(":\n")
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		b.WriteString("  - ")
		b.WriteString(strconv.Quote(trimmed))
		b.WriteByte('\n')
	}
}

func blockYAMLSequence(data string) []string {
	var list []string
	for line := range strings.SplitSeq(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		value, ok := strings.CutPrefix(line, "- ")
		if !ok {
			break
		}
		list = append(list, value)
	}
	return list
}

func flowYAMLSequence(data string) []string {
	var list []string
	var quote rune
	escaped := false
	start := 0
	for i, char := range data {
		switch {
		case escaped:
			escaped = false
		case quote == '"' && char == '\\':
			escaped = true
		case quote != 0:
			if char == quote {
				quote = 0
			}
		case char == '"' || char == '\'':
			quote = char
		case char == ',':
			list = append(list, data[start:i])
			start = i + 1
		}
	}
	return append(list, data[start:])
}

func companionWorkspace(spec CompanionSpec, project, relativeTo string) (string, []string, error) {
	var roots []string
	for _, path := range spec.WorkspaceRoots {
		if !filepath.IsAbs(path) {
			var err error
			path, err = tools.ConfinedPath(relativeTo, path)
			if err != nil {
				return "", nil, fmt.Errorf("relative workspace root: %w", err)
			}
		}
		root, err := tools.ConfinedPath(path, ".")
		if err != nil {
			return "", nil, fmt.Errorf("workspace root %q: %w", path, err)
		}
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			return "", nil, fmt.Errorf("workspace root %q must be an existing directory", path)
		}
		roots = append(roots, root)
	}
	if len(roots) == 0 {
		if project == "" {
			return "", nil, errors.New("select a workspace or set workspace_roots in persona.md")
		}
		root, err := tools.ConfinedPath(project, ".")
		return root, nil, err
	}
	if project == "" {
		return roots[0], roots, nil
	}
	for _, root := range roots {
		if path, err := tools.ConfinedPath(root, project); err == nil {
			return path, roots, nil
		}
	}
	return "", nil, errors.New("project is outside Companion workspace_roots")
}

type CompanionChat struct {
	TabID   string
	CompanionID string
	Kind    events.SessionKind
}

func (s *Service) CreateSideChat(companion, sourceTabID, throughMsgID string) (CompanionChat, error) {
	if !validCompanionSlug(companion) {
		return CompanionChat{}, errors.New("invalid Companion slug")
	}
	if s.Deps.Memory == nil {
		return CompanionChat{}, errors.New("memory engine unavailable")
	}
	if (sourceTabID == "") != (throughMsgID == "") {
		return CompanionChat{}, errors.New("a fork requires both source chat and msg_id")
	}
	var prefix []byte
	if sourceTabID != "" {
		sourceCompanion, chat, err := companionChat(sourceTabID)
		if err != nil || sourceCompanion != companion {
			return CompanionChat{}, errors.New("fork source must belong to the same Companion")
		}
		source, err := s.Deps.Memory.StartSession(companion, memory.SessionKindCompanion, chat+".jsonl")
		if err != nil {
			return CompanionChat{}, err
		}
		read := func() error {
			found := false
			malformed, err := sessionlog.Visit(source.LogPath(), func(record sessionlog.Record) error {
				prefix = append(prefix, record.Line...)
				if prefix[len(prefix)-1] != '\n' {
					prefix = append(prefix, '\n')
				}
				if record.MsgID == throughMsgID {
					found = true
					return io.EOF
				}
				return nil
			})
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if malformed > 0 {
				return errors.New("fork prefix contains malformed records")
			}
			if !found {
				return fmt.Errorf("msg_id %q not found", throughMsgID)
			}
			return nil
		}
		// Appends and changes to an active source must not race the fork.
		s.mu.Lock()
		active := s.sessions[sourceTabID]
		if active != nil {
			active.mu.Lock()
		}
		if active != nil && (active.running || active.stopping) {
			err = errors.New("source chat is busy")
		} else {
			err = read()
		}
		if active != nil {
			active.mu.Unlock()
		}
		s.mu.Unlock()
		if err != nil {
			return CompanionChat{}, err
		}
	}
	side := "side-" + strings.ToLower(rand.Text())
	target, err := s.Deps.Memory.StartSession(companion, memory.SessionKindCompanion, side+".jsonl")
	if err != nil {
		return CompanionChat{}, err
	}
	if err := writeForkPath(target.LogPath(), prefix, false); err != nil {
		return CompanionChat{}, err
	}
	if err := target.RefreshJournalIndex(context.Background()); err != nil {
		s.searchError(err)
	}
	return CompanionChat{TabID: "companion:" + companion + ":" + side, CompanionID: companion, Kind: events.SessionKindSide}, nil
}

func (s *Service) ListCompanionChats(companion string) ([]CompanionChat, error) {
	main, err := MainTabID(companion)
	if err != nil {
		return nil, err
	}
	if s.Deps.Memory == nil {
		return nil, errors.New("memory engine unavailable")
	}
	owner, err := s.Deps.Memory.StartSession(companion, memory.SessionKindCompanion, "main.jsonl")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Dir(owner.LogPath()))
	if err != nil {
		return nil, err
	}
	chats := []CompanionChat{{TabID: main, CompanionID: companion, Kind: events.SessionKindMain}}
	for _, entry := range entries {
		chat, ok := strings.CutSuffix(entry.Name(), ".jsonl")
		if !ok || !entry.Type().IsRegular() || !strings.HasPrefix(chat, "side-") {
			continue
		}
		tabID := "companion:" + companion + ":" + chat
		if _, _, err := companionChat(tabID); err == nil {
			chats = append(chats, CompanionChat{TabID: tabID, CompanionID: companion, Kind: events.SessionKindSide})
		}
	}
	return chats, nil
}
