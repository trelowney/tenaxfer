package engine

import "sync"

// Secrets = hesla/passphrase. Na Windows Správce pověření (secrets_windows.go), jinde jen v paměti (testy).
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
