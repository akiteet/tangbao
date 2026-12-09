package acphost

import (
	"strings"
)

type sessionRegistry struct {
	sessions map[string]*acpSession
	tabs     map[string]*acpTab
}

func (s *Service) sessionRegistry() *sessionRegistry {
	s.sessionMappings.sessions = s.sessions
	s.sessionMappings.tabs = s.tabs
	return &s.sessionMappings
}

func (r *sessionRegistry) registerSession(key string, session *acpSession) {
	r.sessions[key] = session
}

func (r *sessionRegistry) unregisterSession(key string) {
	delete(r.sessions, key)
}

func (r *sessionRegistry) unregisterSessions(session *acpSession) {
	for key, current := range r.sessions {
		if current == session {
			delete(r.sessions, key)
		}
	}
}

func (r *sessionRegistry) registerTab(id string, tab *acpTab) {
	r.tabs[id] = tab
}

func (r *sessionRegistry) unregisterTab(id string) {
	delete(r.tabs, id)
}

func (r *sessionRegistry) unregisterTabs(tab *acpTab) {
	for id, current := range r.tabs {
		if current == tab {
			delete(r.tabs, id)
		}
	}
}

func (r *sessionRegistry) registerPoolSession(pool *acpPool, id string, session *acpSession) {
	pool.sessions[id] = session
}

func (r *sessionRegistry) unregisterPoolSession(pool *acpPool, id string, session *acpSession) {
	if pool.sessions[id] == session {
		delete(pool.sessions, id)
	}
}

func (r *sessionRegistry) initializeTabs(s *Service) {
	s.tabs = make(map[string]*acpTab)
	r.tabs = s.tabs
}

func (s *Service) sessionTabIDLocked(session *acpSession) string {
	for id, tab := range s.tabs {
		if s.sessions[tab.key] == session {
			return id
		}
	}
	for key, candidate := range s.sessions {
		if candidate == session && !strings.HasPrefix(key, "\x00") {
			return key
		}
	}
	return ""
}
