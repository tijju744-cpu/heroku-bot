package bot

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
)

type keyStore struct {
	path string
	aead cipher.AEAD
}

func newKeyStore(path, secret string) (*keyStore, error) {
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("BOT_TOKEN is required for key encryption")
	}
	sum := sha256.Sum256([]byte(secret))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &keyStore{path: path, aead: aead}, nil
}

func (s *keyStore) Load() (map[int64]string, error) {
	if encrypted := strings.TrimSpace(os.Getenv("BOT_ENCRYPTED_KEYS")); encrypted != "" {
		return s.LoadEncrypted(encrypted)
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[int64]string{}, nil
		}
		return nil, err
	}
	return s.LoadEncrypted(strings.TrimSpace(string(data)))
}

func (s *keyStore) LoadEncrypted(encrypted string) (map[int64]string, error) {
	var stored map[string]string
	if err := s.LoadJSONText(encrypted, &stored); err != nil {
		return nil, err
	}
	keys := make(map[int64]string, len(stored))
	for idText, key := range stored {
		id, err := strconv.ParseInt(idText, 10, 64)
		if err == nil {
			keys[id] = key
		}
	}
	return keys, nil
}

func (s *keyStore) LoadJSON(path, envName string, value any) error {
	encrypted := strings.TrimSpace(os.Getenv(envName))
	if encrypted == "" {
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		encrypted = strings.TrimSpace(string(data))
	}
	if encrypted == "" {
		return nil
	}
	return s.LoadJSONText(encrypted, value)
}

func (s *keyStore) LoadJSONText(encrypted string, value any) error {
	plaintext, err := s.decrypt(encrypted)
	if err != nil {
		return err
	}
	return json.Unmarshal(plaintext, value)
}

func (s *keyStore) decrypt(encrypted string) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, err
	}
	if len(decoded) < s.aead.NonceSize() {
		return nil, errors.New("invalid encrypted key store")
	}
	nonce, ciphertext := decoded[:s.aead.NonceSize()], decoded[s.aead.NonceSize():]
	return s.aead.Open(nil, nonce, ciphertext, nil)
}

func (s *keyStore) Save(keys map[int64]string) error {
	stored := make(map[string]string, len(keys))
	for id, key := range keys {
		stored[strconv.FormatInt(id, 10)] = key
	}
	return s.SaveJSON(s.path, stored)
}

func (s *keyStore) Encrypted(keys map[int64]string) (string, error) {
	stored := make(map[string]string, len(keys))
	for id, key := range keys {
		stored[strconv.FormatInt(id, 10)] = key
	}
	return s.EncryptedJSON(stored)
}

func (s *keyStore) SaveJSON(path string, value any) error {
	encrypted, err := s.EncryptedJSON(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(encrypted), 0600)
}

func (s *keyStore) EncryptedJSON(value any) (string, error) {
	plaintext, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ciphertext := s.aead.Seal(nil, nonce, plaintext, nil)
	payload := append(nonce, ciphertext...)
	return base64.StdEncoding.EncodeToString(payload), nil
}
