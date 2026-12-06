package engine

import "sync"

// Secrets = passwords/passphrases. FileSecrets in Tenaxfer-data (filesecrets.go); MemSecrets in memory (tests).
type Secrets interface {
	Get(serverID string) (string, error)
	Set(serverID, secret string) error
	Delete(serverID string) error
}

type MemSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func NewMemSecrets() *MemSecrets { return &MemSecrets{m: map[string]string{}} }

func (s *MemSecrets) Get(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[id], nil
}
func (s *MemSecrets) Set(id, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[id] = v
	return nil
}
func (s *MemSecrets) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	return nil
}
