package tangma

import (
    "errors"
    "io"
)

func (s *Service) cancel(state *Session) error {
    state.mu.Lock()
    defer state.mu.Unlock()
    if state.cancel == nil { return errors.New("no turn running") }
    state.accepting = false
    if state.cancelSource == "" { state.cancelSource = "user" }
    state.cancel()
    return nil
}

func (s *Service) stop(state *Session, source string) <-chan struct{} {
    state.mu.Lock()
    defer state.mu.Unlock()
    state.stopping, state.accepting = true, false
    done := state.done
    if state.cancel != nil {
        if state.cancelSource == "" { state.cancelSource = source }
        state.cancel()
    }
    return done
}

func (s *Service) close(state *Session) error {
    done := s.stop(state, "session_close")
    if done != nil { <-done }
    var err error
    if state.agent != nil && state.agent.Tools != nil {
        for _, tool := range state.agent.Tools.List() {
            if closer, ok := tool.(io.Closer); ok { err = errors.Join(err, closer.Close()) }
        }
    }
    return err
}
