package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"time"
)

// persistedSession contains the small amount of server-side session state that
// must survive a gateway restart. Destination cookies live in the proxy
// engine and are persisted separately by the engine.
type persistedSession struct {
	ID          string    `json:"id"`
	RefreshHash string    `json:"refreshHash"`
	Role        string    `json:"role"`
	IP          string    `json:"ip,omitempty"`
	UserAgent   string    `json:"userAgent,omitempty"`
	DeviceHash  string    `json:"deviceHash,omitempty"`
	EngineID    string    `json:"engineId,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	LastSeen    time.Time `json:"lastSeen"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

type encryptedSessionFile struct {
	Version    int    `json:"version"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

func (a *app) sessionStoreFile() string {
	if a.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(a.cfg.dataDir, "sessions.enc")
}

// persistSessions writes an encrypted, atomic snapshot. Encryption is
// important because the file contains device/IP metadata and refresh-token
// hashes that must not become usable if the host's data directory is copied.
func (a *app) persistSessions() error {
	a.sessionStoreMu.Lock()
	defer a.sessionStoreMu.Unlock()
	path := a.sessionStoreFile()
	if path == "" || len(a.cfg.cookieKey) == 0 {
		return nil
	}

	a.mu.Lock()
	items := make([]persistedSession, 0, len(a.sessions))
	now := time.Now()
	for id, sess := range a.sessions {
		if sess == nil || now.After(sess.expiresAt) {
			continue
		}
		items = append(items, persistedSession{
			ID:          id,
			RefreshHash: hex.EncodeToString(sess.refreshHash[:]),
			Role:        sess.role,
			IP:          sess.ip,
			UserAgent:   sess.userAgent,
			DeviceHash:  sess.deviceHash,
			EngineID:    sess.engineID,
			CreatedAt:   sess.createdAt,
			LastSeen:    sess.lastSeen,
			ExpiresAt:   sess.expiresAt,
		})
	}
	a.mu.Unlock()

	plain, err := json.Marshal(items)
	if err != nil {
		return fmt.Errorf("encode sessions: %w", err)
	}
	block, err := aes.NewCipher(a.cfg.cookieKey)
	if err != nil {
		return fmt.Errorf("create session cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("create session AEAD: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("generate session nonce: %w", err)
	}
	sealed := gcm.Seal(nil, nonce, plain, []byte("norav-session-store-v1"))

	file := encryptedSessionFile{
		Version:    1,
		Nonce:      base64.RawURLEncoding.EncodeToString(nonce),
		Ciphertext: base64.RawURLEncoding.EncodeToString(sealed),
	}
	encoded, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("encode encrypted sessions: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create session data directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("secure session data directory: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(encoded, '\n'), 0600); err != nil {
		return fmt.Errorf("write session snapshot: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace session snapshot: %w", err)
	}
	return nil
}

func (a *app) loadPersistedSessions() error {
	path := a.sessionStoreFile()
	if path == "" || len(a.cfg.cookieKey) == 0 {
		return nil
	}
	encoded, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read session snapshot: %w", err)
	}
	var file encryptedSessionFile
	if err := json.Unmarshal(encoded, &file); err != nil {
		return fmt.Errorf("decode session snapshot: %w", err)
	}
	if file.Version != 1 {
		return fmt.Errorf("unsupported session snapshot version %d", file.Version)
	}
	nonce, err := base64.RawURLEncoding.DecodeString(file.Nonce)
	if err != nil {
		return fmt.Errorf("decode session nonce: %w", err)
	}
	sealed, err := base64.RawURLEncoding.DecodeString(file.Ciphertext)
	if err != nil {
		return fmt.Errorf("decode session ciphertext: %w", err)
	}
	block, err := aes.NewCipher(a.cfg.cookieKey)
	if err != nil {
		return fmt.Errorf("create session cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("create session AEAD: %w", err)
	}
	if len(nonce) != gcm.NonceSize() {
		return errors.New("invalid session nonce length")
	}
	plain, err := gcm.Open(nil, nonce, sealed, []byte("norav-session-store-v1"))
	if err != nil {
		return fmt.Errorf("decrypt session snapshot: %w", err)
	}
	var items []persistedSession
	if err := json.Unmarshal(plain, &items); err != nil {
		return fmt.Errorf("decode persisted sessions: %w", err)
	}

	a.mu.Lock()
	for _, item := range items {
		if item.ID == "" || time.Now().After(item.ExpiresAt) {
			continue
		}
		hash, err := hex.DecodeString(item.RefreshHash)
		if err != nil || len(hash) != 32 {
			continue
		}
		jar, _ := cookiejar.New(nil)
		var refreshHash [32]byte
		copy(refreshHash[:], hash)
		role := item.Role
		if role != "owner" && role != "friend" {
			role = "friend"
		}
		a.sessions[item.ID] = &session{
			jar: jar, lastSeen: item.LastSeen, createdAt: item.CreatedAt,
			expiresAt: item.ExpiresAt, refreshHash: refreshHash, role: role,
			ip: item.IP, userAgent: item.UserAgent, deviceHash: item.DeviceHash,
			engineID: item.EngineID,
		}
	}
	a.mu.Unlock()
	return nil
}

func (a *app) removeExpiredSessions() int {
	now := time.Now()
	removed := 0
	a.mu.Lock()
	for id, sess := range a.sessions {
		if sess == nil || now.After(sess.expiresAt) {
			delete(a.sessions, id)
			removed++
		}
	}
	a.mu.Unlock()
	return removed
}
