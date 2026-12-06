package engine

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/argon2"
)

// FileSecrets: server passwords in Tenaxfer-data/secrets.json (portable, like FileZilla).
//   - without a master password: AES-GCM with a key built into the program = protection only against a glance into the file
//   - with a master password: key from Argon2id(master password) – the passwords cannot be read without it
type FileSecrets struct {
	mu     sync.Mutex
	path   string
	data   secretsFile
	key    []byte // nil = locked (master password not entered)
	loaded bool
}

type secretsFile struct {
	Master bool              `json:"master"`
	Salt   string            `json:"salt,omitempty"`
	Check  string            `json:"check,omitempty"` // encrypted known text → verifies the master password
	Items  map[string]string `json:"items"`
}

var ErrLocked error = tErr("passwords are locked – enter the master password")
var ErrBadMaster error = tErr("wrong master password")

const checkText = "spojka-ok" // fixed since the Spojka era (existing secrets.json files)

// The seed text is a fixed constant (in Czech): changing it would make existing secrets.json files unreadable.
func builtinKey() []byte {
	k := sha256.Sum256([]byte("tenaxfer/secrets/v1 – bez hlavního hesla jen zamlžení"))
	return k[:]
}

func masterKey(pw string, salt []byte) []byte {
	return argon2.IDKey([]byte(pw), salt, 3, 64*1024, 2, 32)
}

func NewFileSecrets(dir string) (*FileSecrets, error) {
	s := &FileSecrets{path: filepath.Join(dir, "secrets.json"), data: secretsFile{Items: map[string]string{}}}
	if err := readJSON(s.path, &s.data); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if s.data.Items == nil {
		s.data.Items = map[string]string{}
	}
	if !s.data.Master {
		s.key = builtinKey()
	}
	return s, nil
}

func seal(key []byte, plain string) (string, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	g, _ := cipher.NewGCM(b)
	nonce := make([]byte, g.NonceSize())
	rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func open(key []byte, enc string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	g, _ := cipher.NewGCM(b)
	if len(raw) < g.NonceSize() {
		return "", Err("corrupted password")
	}
	p, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
	return string(p), err
}

func (s *FileSecrets) save() error { return writeJSON(s.path, s.data) }

func (s *FileSecrets) Locked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.key == nil
}

func (s *FileSecrets) HasMaster() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Master
}

func (s *FileSecrets) Unlock(pw string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.data.Master {
		return nil
	}
	salt, _ := base64.StdEncoding.DecodeString(s.data.Salt)
	k := masterKey(pw, salt)
	if c, err := open(k, s.data.Check); err != nil || c != checkText {
		return ErrBadMaster
	}
	s.key = k
	return nil
}

// SetMaster: change/remove the master password (new == "" → no master password). Everything is re-encrypted.
func (s *FileSecrets) SetMaster(old, new string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.Master {
		salt, _ := base64.StdEncoding.DecodeString(s.data.Salt)
		k := masterKey(old, salt)
		if c, err := open(k, s.data.Check); err != nil || c != checkText {
			return ErrBadMaster
		}
		s.key = k
	}
	plain := map[string]string{}
	for id, enc := range s.data.Items {
		p, err := open(s.key, enc)
		if err != nil {
			return err
		}
		plain[id] = p
	}
	nd := secretsFile{Items: map[string]string{}}
	var nk []byte
	if new == "" {
		nk = builtinKey()
	} else {
		salt := make([]byte, 16)
		rand.Read(salt)
		nk = masterKey(new, salt)
		nd.Master, nd.Salt = true, base64.StdEncoding.EncodeToString(salt)
		chk, err := seal(nk, checkText)
		if err != nil {
			return err
		}
		nd.Check = chk
	}
	for id, p := range plain {
		enc, err := seal(nk, p)
		if err != nil {
			return err
		}
		nd.Items[id] = enc
	}
	old2 := s.data
	s.data = nd
	if err := s.save(); err != nil {
		s.data = old2
		return err
	}
	s.key = nk
	return nil
}

func (s *FileSecrets) Get(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	enc, ok := s.data.Items[id]
	if !ok {
		return "", nil
	}
	if s.key == nil {
		return "", ErrLocked
	}
	return open(s.key, enc)
}

func (s *FileSecrets) Set(id, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key == nil {
		return ErrLocked
	}
	if v == "" {
		delete(s.data.Items, id)
		return s.save()
	}
	enc, err := seal(s.key, v)
	if err != nil {
		return err
	}
	s.data.Items[id] = enc
	return s.save()
}

func (s *FileSecrets) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data.Items, id)
	return s.save()
}
