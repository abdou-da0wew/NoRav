package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStateStoreEncryptsAndAuthenticates(t *testing.T) {
	dir := t.TempDir()
	store, err := newStateStore([]byte("test-cookie-signing-key"), dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	type payload struct{ Secret string }
	if err := store.writeEncrypted(path, payload{Secret: "session-value"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "session-value") {
		t.Fatal("state file contains plaintext")
	}
	var decoded payload
	if err := store.readEncrypted(path, &decoded); err != nil || decoded.Secret != "session-value" {
		t.Fatalf("readEncrypted() = (%q, %v)", decoded.Secret, err)
	}
	raw[len(raw)-4] ^= 0xff
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.readEncrypted(path, &decoded); err == nil {
		t.Fatal("tampered state file was accepted")
	}
}

func TestPersistentCookieJarSurvivesSnapshotRestore(t *testing.T) {
	jar, err := newPersistentCookieJar(nil)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse("https://example.com/account/")
	jar.SetCookies(target, []*http.Cookie{{Name: "session", Value: "durable", Path: "/", MaxAge: 3600}})
	restored, err := restorePersistentCookieJar(jar.snapshot(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cookies := restored.Cookies(&url.URL{Scheme: "https", Host: "example.com", Path: "/"})
	if len(cookies) != 1 || cookies[0].Name != "session" || cookies[0].Value != "durable" {
		t.Fatalf("restored cookies = %#v", cookies)
	}
}

func TestCanonicalOriginAndProfileTokenAreStableAndSiteBound(t *testing.T) {
	origin, err := canonicalOrigin("https://Example.com:443/")
	if err != nil || origin != "https://example.com" {
		t.Fatalf("canonicalOrigin() = (%q, %v)", origin, err)
	}
	a := &app{cfg: config{cookieKey: []byte("test-cookie-signing-key")}}
	first := a.profileToken("sid", "engine", origin)
	again := a.profileToken("sid", "engine", origin)
	other := a.profileToken("sid", "engine", "https://other.example")
	if first == "" || first != again || first == other {
		t.Fatal("profile tokens must be stable and destination-bound")
	}
}

func TestAddProfileTokenToDocumentInjectsBoundMeta(t *testing.T) {
	a := &app{cfg: config{cookieKey: []byte("test-cookie-signing-key")}}
	req := httptest.NewRequest(http.MethodGet, "http://proxy.invalid/engine-id/https://example.com/page", nil)
	req = req.WithContext(context.WithValue(req.Context(), engineSessionContextKey{}, engineSessionContext{sessionKey: "sid", engineID: "engine-id"}))
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("<html><head></head><body>ok</body></html>")),
		Request:    req,
	}
	response.Header.Set("Content-Type", "text/html; charset=utf-8")
	a.addProfileTokenToDocument(response)
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, expected := range []string{"norav-profile-token", "data-site=\"https://example.com\"", "content=\"", "<head>"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("injected document missing %q: %s", expected, text)
		}
	}
	if response.Header.Get("Set-Cookie") == "" {
		t.Fatal("profile token fallback cookie was not set")
	}
}

func TestProfileEndpointRequiresBoundToken(t *testing.T) {
	store, err := newStateStore([]byte("test-cookie-signing-key"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{
		cfg:      config{cookieKey: []byte("test-cookie-signing-key")},
		sessions: map[string]*session{"sid": {expiresAt: time.Now().Add(time.Hour), engineID: "engine-id"}},
		state:    store,
	}
	site := "https://example.com"
	token := a.profileToken("sid", "engine-id", site)
	makeRequest := func(value string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/profile?site="+url.QueryEscape(site), nil)
		req.AddCookie(&http.Cookie{Name: authCookie, Value: a.signAuth(time.Now().Add(time.Hour))})
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "sid"})
		req.Header.Set("X-NoRav-Profile-Token", value)
		return req
	}
	bad := httptest.NewRecorder()
	a.handleProfile(bad, makeRequest("wrong"))
	if bad.Code != http.StatusForbidden {
		t.Fatalf("wrong token status = %d", bad.Code)
	}
	good := httptest.NewRecorder()
	a.handleProfile(good, makeRequest(token))
	if good.Code != http.StatusOK {
		t.Fatalf("valid token status = %d: %s", good.Code, good.Body.String())
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(good.Body.Bytes(), &result); err != nil || result["state"] == nil {
		t.Fatalf("unexpected profile response: %s", good.Body.String())
	}
}

func TestInjectProfileMetaPreservesUTF8OffsetsAndHeadOrdering(t *testing.T) {
	meta := []byte(`<meta name="norav-profile-token" content="tok">`)
	withHead := injectProfileMeta([]byte(`<html><HEAD lang="tr"><title>İstanbul</title><script src="/task.js"></script></HEAD></html>`), meta)
	expectedHead := `<html><HEAD lang="tr"><meta name="norav-profile-token" content="tok"><title>İstanbul</title><script src="/task.js"></script></HEAD></html>`
	if string(withHead) != expectedHead {
		t.Fatalf("injectProfileMeta(<head>) = %q, want %q", string(withHead), expectedHead)
	}
	closingOnly := injectProfileMeta([]byte(`<!-- İstanbul --></HEAD><body>ok</body>`), meta)
	expectedClosing := `<!-- İstanbul --><meta name="norav-profile-token" content="tok"></HEAD><body>ok</body>`
	if string(closingOnly) != expectedClosing {
		t.Fatalf("injectProfileMeta(</head>) = %q, want %q", string(closingOnly), expectedClosing)
	}
}

func TestAddProfileTokenSkipsAjaxSubframesAndNon2xxResponses(t *testing.T) {
	a := &app{cfg: config{cookieKey: []byte("test-cookie-signing-key")}}
	cases := []struct {
		name   string
		path   string
		status int
		dest   string
	}{
		{name: "ajax_fragment", path: "/engine-id!a/https://example.com/partial", status: http.StatusOK},
		{name: "nested_iframe", path: "/engine-id!i/https://ads.example/frame", status: http.StatusOK},
		{name: "fetch_dest_empty", path: "/engine-id/https://example.com/partial", status: http.StatusOK, dest: "empty"},
		{name: "not_modified", path: "/engine-id/https://example.com/page", status: http.StatusNotModified},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "http://proxy.invalid"+tc.path, nil)
		if tc.dest != "" {
			req.Header.Set("Sec-Fetch-Dest", tc.dest)
		}
		req = req.WithContext(context.WithValue(req.Context(), engineSessionContextKey{}, engineSessionContext{sessionKey: "sid", engineID: "engine-id"}))
		response := &http.Response{
			StatusCode: tc.status,
			Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader("<div>fragment</div>")),
			Request:    req,
		}
		a.addProfileTokenToDocument(response)
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("%s: read body: %v", tc.name, err)
		}
		if string(body) != "<div>fragment</div>" {
			t.Fatalf("%s: body modified to %q", tc.name, string(body))
		}
		if response.Header.Get("Set-Cookie") != "" {
			t.Fatalf("%s: unexpected Set-Cookie %q", tc.name, response.Header.Get("Set-Cookie"))
		}
	}
}
