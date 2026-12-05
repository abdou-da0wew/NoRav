package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPersistedSessionsAreEncryptedAndRestored(t *testing.T) {
	dir := t.TempDir()
	key := []byte("0123456789abcdef0123456789abcdef")
	a := &app{
		cfg:      config{dataDir: dir, cookieKey: key},
		sessions: make(map[string]*session),
	}
	expires := time.Now().Add(time.Hour)
	a.putSession("session-id", "refresh-token", expires)

	raw, err := os.ReadFile(filepath.Join(dir, "sessions.enc"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("session-id")) || bytes.Contains(raw, []byte("refresh-token")) {
		t.Fatal("session snapshot contains plaintext session data")
	}

	restored := &app{
		cfg:      config{dataDir: dir, cookieKey: key},
		sessions: make(map[string]*session),
	}
	if err := restored.loadPersistedSessions(); err != nil {
		t.Fatal(err)
	}
	sess := restored.getSession("session-id")
	if sess == nil {
		t.Fatal("persisted session was not restored")
	}
	if _, ok := restored.rotateSession("session-id", "refresh-token", "next-token"); !ok {
		t.Fatal("persisted refresh hash was not restored")
	}
}

func TestPersistedSessionRejectsWrongEncryptionKey(t *testing.T) {
	dir := t.TempDir()
	a := &app{
		cfg:      config{dataDir: dir, cookieKey: []byte("0123456789abcdef0123456789abcdef")},
		sessions: make(map[string]*session),
	}
	a.putSession("session-id", "refresh-token", time.Now().Add(time.Hour))

	other := &app{
		cfg:      config{dataDir: dir, cookieKey: []byte("abcdef0123456789abcdef0123456789")},
		sessions: make(map[string]*session),
	}
	if err := other.loadPersistedSessions(); err == nil {
		t.Fatal("a snapshot encrypted with another key must be rejected")
	}
}
