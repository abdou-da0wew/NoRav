package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxPersistedProfileBytes = 2 << 20

type encryptedBlob struct {
	Version    int    `json:"version"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

type stateStore struct {
	key [32]byte
	dir string
	mu  sync.Mutex
}

func newStateStore(cookieKey []byte, dir string) (*stateStore, error) {
	if len(cookieKey) < 16 {
		return nil, errors.New("state store requires a signing key")
	}
	if strings.TrimSpace(dir) == "" {
		dir = "data"
	}
	seed := sha256.Sum256(append([]byte("norav-state-encryption:"), cookieKey...))
	store := &stateStore{key: seed, dir: dir}
	if err := os.MkdirAll(store.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create state directory: %w", err)
	}
	if err := os.Chmod(store.dir, 0o700); err != nil {
		return nil, fmt.Errorf("secure state directory: %w", err)
	}
	return store, nil
}

func (s *stateStore) digest(parts ...string) string {
	mac := hmac.New(sha256.New, s.key[:])
	for _, part := range parts {
		_, _ = mac.Write([]byte(part))
		_, _ = mac.Write([]byte{0})
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *stateStore) writeEncrypted(path string, value any) error {
	plaintext, err := json.Marshal(value)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	blob := encryptedBlob{
		Version:    1,
		Nonce:      base64.RawURLEncoding.EncodeToString(nonce),
		Ciphertext: base64.RawURLEncoding.EncodeToString(gcm.Seal(nil, nonce, plaintext, nil)),
	}
	data, err := json.Marshal(blob)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeFileAtomic(path, data, 0o600)
}

func (s *stateStore) readEncrypted(path string, dst any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var blob encryptedBlob
	if err := json.Unmarshal(data, &blob); err != nil {
		return err
	}
	if blob.Version != 1 {
		return errors.New("unsupported state file version")
	}
	nonce, err := base64.RawURLEncoding.DecodeString(blob.Nonce)
	if err != nil {
		return err
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(blob.Ciphertext)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return errors.New("state file authentication failed")
	}
	return json.Unmarshal(plaintext, dst)
}

func (s *stateStore) sessionsPath() string { return filepath.Join(s.dir, "sessions.json") }

func (s *stateStore) profileRoot() string { return filepath.Join(s.dir, "profiles") }

func (s *stateStore) profileDir(sessionID string) string {
	return filepath.Join(s.profileRoot(), s.digest("session", sessionID))
}

func (s *stateStore) profilePath(sessionID, site string) string {
	return filepath.Join(s.profileDir(sessionID), s.digest("site", site)+".json")
}

func (s *stateStore) removeSessionState(sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.RemoveAll(s.profileDir(sessionID))
}

func (s *stateStore) deleteProfile(sessionID, site string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.profilePath(sessionID, site)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *stateStore) pruneProfiles(active map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.profileRoot())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	activeDirs := make(map[string]bool, len(active))
	for id := range active {
		activeDirs[s.digest("session", id)] = true
	}
	for _, entry := range entries {
		if entry.IsDir() && !activeDirs[entry.Name()] {
			if err := os.RemoveAll(filepath.Join(s.profileRoot(), entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

type cookieJarSnapshot struct {
	Sources map[string][]http.Cookie `json:"sources,omitempty"`
}

type persistentCookieJar struct {
	mu       sync.Mutex
	jar      *cookiejar.Jar
	sources  map[string]map[string]http.Cookie
	onChange func()
}

func newPersistentCookieJar(onChange func()) (*persistentCookieJar, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &persistentCookieJar{jar: jar, sources: make(map[string]map[string]http.Cookie), onChange: onChange}, nil
}

func restorePersistentCookieJar(snapshot cookieJarSnapshot, onChange func()) (*persistentCookieJar, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	result := &persistentCookieJar{jar: jar, sources: make(map[string]map[string]http.Cookie), onChange: onChange}
	for source, cookies := range snapshot.Sources {
		parsed, err := url.Parse(source)
		if err != nil || !parsed.IsAbs() {
			continue
		}
		for i := range cookies {
			stored := cookies[i]
			if !stored.Expires.IsZero() && stored.Expires.Before(time.Now()) {
				continue
			}
			stored.MaxAge = 0
			cookie := stored
			jar.SetCookies(parsed, []*http.Cookie{&cookie})
			identity := cookieIdentity(&cookie, parsed)
			if result.sources[source] == nil {
				result.sources[source] = make(map[string]http.Cookie)
			}
			result.sources[source][identity] = cookie
		}
	}
	return result, nil
}

func cookieIdentity(cookie *http.Cookie, u *url.URL) string {
	domain := strings.ToLower(strings.TrimPrefix(cookie.Domain, "."))
	if domain == "" {
		domain = strings.ToLower(u.Hostname())
	}
	path := cookie.Path
	if path == "" {
		path = u.Path
		if path == "" || !strings.HasPrefix(path, "/") {
			path = "/"
		}
		if idx := strings.LastIndex(path, "/"); idx > 0 {
			path = path[:idx]
		}
	}
	return domain + "\x00" + path + "\x00" + cookie.Name
}

func storageCookie(cookie *http.Cookie) http.Cookie {
	stored := *cookie
	if stored.MaxAge > 0 {
		stored.Expires = time.Now().Add(time.Duration(stored.MaxAge) * time.Second)
		stored.MaxAge = 0
	}
	stored.Raw = ""
	stored.Unparsed = nil
	return stored
}

func (j *persistentCookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	source := u.String()
	j.mu.Lock()
	j.jar.SetCookies(u, cookies)
	for _, cookie := range cookies {
		if cookie == nil {
			continue
		}
		identity := cookieIdentity(cookie, u)
		removed := cookie.MaxAge < 0 || (!cookie.Expires.IsZero() && cookie.Expires.Before(time.Now()))
		for _, candidates := range j.sources {
			delete(candidates, identity)
		}
		if removed {
			continue
		}
		if j.sources[source] == nil {
			j.sources[source] = make(map[string]http.Cookie)
		}
		j.sources[source][identity] = storageCookie(cookie)
	}
	j.mu.Unlock()
	if j.onChange != nil {
		j.onChange()
	}
}

func (j *persistentCookieJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.jar.Cookies(u)
}

func (j *persistentCookieJar) snapshot() cookieJarSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	output := cookieJarSnapshot{Sources: make(map[string][]http.Cookie, len(j.sources))}
	now := time.Now()
	for source, candidates := range j.sources {
		for _, cookie := range candidates {
			if !cookie.Expires.IsZero() && cookie.Expires.Before(now) {
				continue
			}
			output.Sources[source] = append(output.Sources[source], cookie)
		}
	}
	return output
}

type persistedSession struct {
	ID          string            `json:"id"`
	LastSeen    time.Time         `json:"lastSeen"`
	CreatedAt   time.Time         `json:"createdAt"`
	ExpiresAt   time.Time         `json:"expiresAt"`
	RefreshHash string            `json:"refreshHash"`
	Role        string            `json:"role"`
	IP          string            `json:"ip"`
	UserAgent   string            `json:"userAgent"`
	DeviceHash  string            `json:"deviceHash"`
	EngineID    string            `json:"engineId,omitempty"`
	Jar         cookieJarSnapshot `json:"jar"`
}

func (a *app) persistSessions() {
	if a.state == nil || a.sessions == nil {
		return
	}
	a.mu.Lock()
	items := make([]persistedSession, 0, len(a.sessions))
	now := time.Now()
	for id, sess := range a.sessions {
		if sess == nil || now.After(sess.expiresAt) {
			continue
		}
		jar := cookieJarSnapshot{}
		if sess.jar != nil {
			jar = sess.jar.snapshot()
		}
		items = append(items, persistedSession{
			ID:          id,
			LastSeen:    sess.lastSeen,
			CreatedAt:   sess.createdAt,
			ExpiresAt:   sess.expiresAt,
			RefreshHash: hex.EncodeToString(sess.refreshHash[:]),
			Role:        sess.role,
			IP:          sess.ip,
			UserAgent:   sess.userAgent,
			DeviceHash:  sess.deviceHash,
			EngineID:    sess.engineID,
			Jar:         jar,
		})
	}
	a.mu.Unlock()
	if err := a.state.writeEncrypted(a.state.sessionsPath(), items); err != nil {
		slogStateError("persist_sessions", err)
	}
}

func (a *app) loadSessions() error {
	if a.state == nil {
		return nil
	}
	var items []persistedSession
	if err := a.state.readEncrypted(a.state.sessionsPath(), &items); err != nil {
		if os.IsNotExist(err) {
			return a.state.pruneProfiles(map[string]bool{})
		}
		return err
	}
	now := time.Now()
	active := make(map[string]bool, len(items))
	for i := range items {
		item := items[i]
		if item.ID == "" || now.After(item.ExpiresAt) {
			continue
		}
		decoded, err := hex.DecodeString(item.RefreshHash)
		if err != nil || len(decoded) != 32 {
			continue
		}
		jar, err := restorePersistentCookieJar(item.Jar, a.persistSessions)
		if err != nil {
			return err
		}
		var refreshHash [32]byte
		copy(refreshHash[:], decoded)
		role := item.Role
		if role == "" {
			role = "owner"
		}
		a.sessions[item.ID] = &session{
			jar:         jar,
			lastSeen:    item.LastSeen,
			createdAt:   item.CreatedAt,
			expiresAt:   item.ExpiresAt,
			refreshHash: refreshHash,
			role:        role,
			ip:          item.IP,
			userAgent:   item.UserAgent,
			deviceHash:  item.DeviceHash,
			engineID:    item.EngineID,
		}
		active[item.ID] = true
	}
	return a.state.pruneProfiles(active)
}

func slogStateError(event string, err error) {
	fmt.Fprintf(os.Stderr, `{"time":%q,"level":"ERROR","msg":%q,"event":%q,"error":%q}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), "state write failed", event, err.Error())
}
