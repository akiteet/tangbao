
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

	"tangbao/internal/indexdb"
	"tangbao/internal/tools"
)

func (s *Service) loadGrant(baozi string, mode indexdb.PermissionMode) (indexdb.Grant, error) {
	if s.Deps.Index != nil && baozi != "" {
		grant, err := s.Deps.Index.GetGrant(context.Background(), baozi)
		if !errors.Is(err, sql.ErrNoRows) { return grant, err }
	}
	return indexdb.Grant{Mode: mode}, nil
}

func (s *Service) rememberPermission(session *Session, request tools.ToolApprovalPayload) error {
	if s.Deps.Index == nil || session.baozi == "" { return nil }
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	grant, err := s.loadGrant(session.baozi, session.defaultPermission)
	if err != nil { return err }
	key := requestKey(request)
	for _, rule := range grant.Rules {
		if rule.Tool == request.Tool && rule.RequestKey == key && rule.Decision == indexdb.RuleAllow {
			return nil
		}
	}
	grant.Rules = append([]indexdb.GrantRule{{
		Tool: request.Tool, RequestKey: key, Decision: indexdb.RuleAllow,
	}}, grant.Rules...)
	return s.Deps.Index.UpsertGrant(context.Background(), session.baozi, grant)
}

func (s *Service) SetBaoziGrant(baozi string, grant indexdb.Grant) error {
	if !validBaoziSlug(baozi) { return errors.New("invalid Baozi slug") }
	if s.Deps.Index == nil { return errors.New("grants database unavailable") }
	for _, rule := range grant.Rules {
		if rule.PathPattern != "" {
			if _, err := filepath.Match(filepath.ToSlash(rule.PathPattern), ""); err != nil {
				return fmt.Errorf("invalid permission path pattern: %w", err)
			}
		}
	}
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	return s.Deps.Index.UpsertGrant(context.Background(), baozi, grant)
}

func requestKey(request tools.ToolApprovalPayload) string {
	data, _ := json.Marshal(request)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func grantDecision(grant indexdb.Grant, request tools.ToolApprovalPayload, root string) (string, error) {
	for _, rule := range grant.Rules {
		if (rule.Tool != "*" && rule.Tool != request.Tool) ||
			(rule.RequestKey != "" && rule.RequestKey != requestKey(request)) ||
			(rule.CommandPrefix != "" && !strings.HasPrefix(request.Command, rule.CommandPrefix)) {
			continue
		}
		if rule.PathPattern != "" {
			matched, err := matchesGrantPath(rule.PathPattern, request.Path, root)
			if err != nil { return "", err }
			if !matched { continue }
			if request.Destination != "" {
				matched, err = matchesGrantPath(rule.PathPattern, request.Destination, root)
				if err != nil { return "", err }
				if !matched { continue }
			}
		}
		return string(rule.Decision), nil
	}
	return "", nil
}

func matchesGrantPath(pattern, path, root string) (bool, error) {
	if path == "" { return false, nil }
	if !filepath.IsAbs(pattern) && filepath.IsAbs(path) {
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) { return false, nil }
		path = rel
	}
	return filepath.Match(filepath.ToSlash(pattern), filepath.ToSlash(path))
}
