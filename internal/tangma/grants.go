package tangma

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"tangbao/internal/indexdb"
	"tangbao/internal/tools"
)

func (s *Service) loadGrant(companion string, mode indexdb.PermissionMode) (indexdb.Grant, error) {
	if s.Deps.Index != nil && companion != "" {
		grant, err := s.Deps.Index.GetGrant(context.Background(), companion)
		if !errors.Is(err, sql.ErrNoRows) {
			return grant, err
		}
	}
	return indexdb.Grant{Mode: mode}, nil
}

func (s *Service) rememberPermission(session *Session, request tools.ToolApprovalPayload) error {
	if s.Deps.Index == nil || session.companion == "" {
		return nil
	}
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	grant, err := s.loadGrant(session.companion, session.defaultPermission)
	if err != nil {
		return err
	}
	key := requestKey(request)
	for _, rule := range grant.Rules {
		if rule.Tool == request.Tool && rule.RequestKey == key && rule.Decision == indexdb.RuleAllow {
			return nil
		}
	}
	grant.Rules = append([]indexdb.GrantRule{{
		Tool: request.Tool, RequestKey: key, Decision: indexdb.RuleAllow,
	}}, grant.Rules...)
	return s.Deps.Index.UpsertGrant(context.Background(), session.companion, grant)
}

func (s *Service) SetCompanionGrant(companion string, grant indexdb.Grant) error {
	if !validCompanionSlug(companion) {
		return errors.New("invalid Companion slug")
	}
	if s.Deps.Index == nil {
		return errors.New("grants database unavailable")
	}
	for _, rule := range grant.Rules {
		if rule.PathPattern != "" {
			if _, err := filepath.Match(filepath.ToSlash(rule.PathPattern), ""); err != nil {
				return fmt.Errorf("invalid permission path pattern: %w", err)
			}
		}
	}
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	return s.Deps.Index.UpsertGrant(context.Background(), companion, grant)
}

func normalizeApprovalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(p))
}

func requestKey(request tools.ToolApprovalPayload) string {
	normalized := request
	normalized.Path = normalizeApprovalPath(request.Path)
	normalized.Destination = normalizeApprovalPath(request.Destination)
	data, _ := json.Marshal(normalized)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func hasUnsafeShellMeta(cmd string) bool {
	if strings.Contains(cmd, "$(") {
		return true
	}
	for i := 0; i < len(cmd); i++ {
		switch cmd[i] {
		case ';', '|', '&', '`', '<', '>', '\n', '\r', 0:
			return true
		}
	}
	return false
}

// matchesCommandPrefix enforces a strict single-command prefix boundary so
// shell chaining, piping, redirection, subshells, newlines, and partial-token
// suffixes (e.g. "git statusfoo") never match a prefix grant.
func matchesCommandPrefix(command, prefix string) bool {
	prefix = strings.TrimSpace(prefix)
	cmd := strings.TrimSpace(command)
	if prefix == "" || cmd == "" {
		return false
	}
	if hasUnsafeShellMeta(cmd) {
		return false
	}
	if !strings.HasPrefix(cmd, prefix) {
		return false
	}
	if len(cmd) == len(prefix) {
		return true
	}
	next, _ := utf8.DecodeRuneInString(cmd[len(prefix):])
	return unicode.IsSpace(next)
}

func grantDecision(grant indexdb.Grant, request tools.ToolApprovalPayload, root string) (string, error) {
	for _, rule := range grant.Rules {
		if (rule.Tool != "*" && rule.Tool != request.Tool) ||
			(rule.RequestKey != "" && rule.RequestKey != requestKey(request)) ||
			(rule.CommandPrefix != "" && !matchesCommandPrefix(request.Command, rule.CommandPrefix)) {
			continue
		}
		if rule.PathPattern != "" {
			matched, err := matchesGrantPath(rule.PathPattern, request.Path, root)
			if err != nil {
				return "", err
			}
			if !matched {
				continue
			}
			if request.Destination != "" {
				matched, err = matchesGrantPath(rule.PathPattern, request.Destination, root)
				if err != nil {
					return "", err
				}
				if !matched {
					continue
				}
			}
		}
		return string(rule.Decision), nil
	}
	return "", nil
}

func matchesGrantPath(pattern, path, root string) (bool, error) {
	if path == "" {
		return false, nil
	}
	if !filepath.IsAbs(pattern) && filepath.IsAbs(path) {
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return false, nil
		}
		path = rel
	}
	return filepath.Match(filepath.ToSlash(pattern), filepath.ToSlash(path))
}
