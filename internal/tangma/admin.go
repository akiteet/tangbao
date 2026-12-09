package tangma

import (
	"errors"
	"os"
	"path/filepath"
	"tangbao/agent"
)

func RunStatus(path string) (string, error) {
	if err := ReconcileRunState(path); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path + ".run.json")
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	state, err := DecodeRunState(data)
	if err != nil {
		return "", err
	}
	if state.Status == "interrupted" {
		return "interrupted", nil
	}
	return state.StopReason, nil
}

func ClearJournal(path string, live bool) error {
	err := os.Remove(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.Remove(path + ".run.json"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if live {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}

func ReplaceHistory(old *agent.Session, messages []agent.Message) *agent.Session {
	window := old.ContextWindow
	if window <= 0 {
		window = agent.DefaultContextWindow
	}
	return &agent.Session{
		Provider: old.Provider, Tools: old.Tools, Messages: messages, Append: old.Append,
		MaxToolIterations: old.MaxToolIterations, ContextWindow: window,
		AutoCompactThreshold: old.AutoCompactThreshold, MaxOutput: old.MaxOutput,
		StaticContext: old.StaticContext, FrozenMemory: old.FrozenMemory, DynamicContext: old.DynamicContext,
		PinnedFacts: append([]string(nil), old.PinnedFacts...), MaxEpochs: old.MaxEpochs,
		ArchiveEpoch: old.ArchiveEpoch, OnMemoryFlush: old.OnMemoryFlush,
	}
}
