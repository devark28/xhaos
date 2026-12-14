package llm

import (
	"errors"
	"os"
	"sync"
)

// Session owns private, disposable adapter state for one conversation. Its
// zero value is ready to use. It carries no conversation history itself.
type Session struct {
	mu     sync.Mutex
	dir    string
	closed bool
}

// WithDir serializes access to scratch state, including cleanup. Only adapters
// that need local state call it; other adapters allocate no directory.
func (s *Session) WithDir(fn func(string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("conversation session is closed")
	}
	if s.dir == "" {
		var err error
		s.dir, err = os.MkdirTemp("", "xhaos-llm-")
		if err != nil {
			return err
		}
	}
	return fn(s.dir)
}

// Reset discards state after compaction. The next turn gets a new directory.
func (s *Session) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remove()
}

// Close waits for a running call and removes all of the conversation's state.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return s.remove()
}

func (s *Session) remove() error {
	if s.dir == "" {
		return nil
	}
	if err := os.RemoveAll(s.dir); err != nil {
		return err
	}
	s.dir = ""
	return nil
}
