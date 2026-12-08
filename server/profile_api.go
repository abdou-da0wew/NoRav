package main

import (
	"bytes"
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const profileSiteCookieName = "__norav_profile_site__"

type engineSessionContextKey struct{}

type engineSessionContext struct {
	sessionKey string
	engineID   string
}

type profileRecord struct {
	Site      string          `json:"site"`
	UpdatedAt time.Time       `json:"updatedAt"`
	State     json.RawMessage `json:"state"`
}

type profileWrite struct {
	State json.RawMessage `json:"state"`
}

var allowedProfileFields = map[string]bool{
	"version":   true,
	"local":     true,
	"session":   true,
	"cookies":   true,
	"indexedDB": true,
	"caches":    true,
}

func (a *app) profileToken(sessionKey, engineID, site string) string {
	mac := hmac.New(sha256.New, a.cfg.cookieKey)
	_, _ = mac.Write([]byte("norav-profile-token:"))
	_, _ = mac.Write([]byte(sessionKey))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(engineID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(site))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *app) profileCookie(token string) string {
	cookie := &http.Cookie{
		Name:        profileSiteCookieName,
		Value:       token,
		Path:        "/",
		MaxAge:      600,
		Secure:      a.cfg.secureCookie,
		SameSite:    a.cfg.cookieSameSite,
		Partitioned: a.cfg.partitionedCookie,
	}
	return cookie.String()
}

func (a *app) currentEngineID(sessionKey string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if sess := a.sessions[sessionKey]; sess != nil {
		return sess.engineID
	}
	return ""
}

func (a *app) addProfileTokenToDocument(response *http.Response) {
	if response == nil || response.Request == nil || response.Request.Method == http.MethodHead || response.Body == nil {
		return
	}
	status := response.StatusCode
	if status < 200 || (status >= 300 && status < 400) || status == http.StatusNoContent || status == http.StatusResetContent {
		return
	}
	if dest := strings.ToLower(strings.TrimSpace(response.Request.Header.Get("Sec-Fetch-Dest"))); dest != "" && dest != "document" && dest != "iframe" {
		return
	}
	segment, _, found := strings.Cut(strings.TrimPrefix(response.Request.URL.Path, "/"), "/")
	if !found || segment == "" || strings.ContainsRune(segment, '!') {
		return
	}
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if mediaType != "text/html" && mediaType != "application/xhtml+xml" {
		return
	}
	contextValue, ok := response.Request.Context().Value(engineSessionContextKey{}).(engineSessionContext)
	if !ok || contextValue.sessionKey == "" || contextValue.engineID == "" {
		return
	}
	target, ok := destinationFromEnginePath(response.Request.URL.Path, "")
	if !ok {
		return
	}
	site, err := canonicalOrigin((&url.URL{Scheme: target.Scheme, Host: target.Host}).String())
	if err != nil {
		return
	}
	token := a.profileToken(contextValue.sessionKey, contextValue.engineID, site)
	response.Header.Add("Set-Cookie", a.profileCookie(token))

	original, err := io.ReadAll(io.LimitReader(response.Body, maxHTMLBytes+1))
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(original))
	if err != nil || len(original) > maxHTMLBytes {
		return
	}
	encoding := strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding")))
	var htmlBody []byte
	switch encoding {
	case "", "identity":
		htmlBody = original
	case "gzip":
		reader, openErr := gzip.NewReader(bytes.NewReader(original))
		if openErr != nil {
			return
		}
		htmlBody, err = io.ReadAll(io.LimitReader(reader, maxHTMLBytes+1))
		closeErr := reader.Close()
		if err != nil || closeErr != nil || len(htmlBody) > maxHTMLBytes {
			return
		}
	default:
		return
	}
	meta := []byte(`<meta name="norav-profile-token" data-site="` + html.EscapeString(site) + `" content="` + token + `">`)
	injected := injectProfileMeta(htmlBody, meta)
	finalBody := injected
	if encoding == "gzip" {
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		if _, err := writer.Write(injected); err != nil {
			_ = writer.Close()
			return
		}
		if err := writer.Close(); err != nil {
			return
		}
		finalBody = compressed.Bytes()
		response.Header.Set("Content-Encoding", "gzip")
	}
	response.Body = io.NopCloser(bytes.NewReader(finalBody))
	response.ContentLength = int64(len(finalBody))
	response.Header.Set("Content-Length", strconv.Itoa(len(finalBody)))
}

func asciiLowerBytes(input []byte) []byte {
	lower := make([]byte, len(input))
	for i, b := range input {
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		lower[i] = b
	}
	return lower
}

func injectProfileMeta(htmlBody, meta []byte) []byte {
	lower := asciiLowerBytes(htmlBody)
	insertAt := func(position int, insertion []byte) []byte {
		output := make([]byte, 0, len(htmlBody)+len(insertion))
		output = append(output, htmlBody[:position]...)
		output = append(output, insertion...)
		output = append(output, htmlBody[position:]...)
		return output
	}
	if index := bytes.Index(lower, []byte("<head")); index >= 0 {
		next := index + len("<head")
		if next < len(lower) && (lower[next] == '>' || lower[next] == ' ' || lower[next] == '\t' || lower[next] == '\r' || lower[next] == '\n' || lower[next] == '/') {
			if end := bytes.IndexByte(lower[index:], '>'); end >= 0 {
				return insertAt(index+end+1, meta)
			}
		}
	}
	if index := bytes.Index(lower, []byte("</head>")); index >= 0 {
		return insertAt(index, meta)
	}
	if index := bytes.Index(lower, []byte("<html")); index >= 0 {
		next := index + len("<html")
		if next < len(lower) && (lower[next] == '>' || lower[next] == ' ' || lower[next] == '\t' || lower[next] == '\r' || lower[next] == '\n') {
			if end := bytes.IndexByte(lower[index:], '>'); end >= 0 {
				return insertAt(index+end+1, append(append([]byte("<head>"), meta...), []byte("</head>")...))
			}
		}
	}
	return append(append([]byte{}, meta...), htmlBody...)
}

func (a *app) handleProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.sameOrigin(r) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut && r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := a.requireSession(w, r); !ok {
		return
	}
	sessionCookieValue, err := r.Cookie(sessionCookie)
	if err != nil || sessionCookieValue.Value == "" {
		http.Error(w, "NoRav session has expired.", http.StatusUnauthorized)
		return
	}
	site, err := canonicalOrigin(r.URL.Query().Get("site"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Invalid website origin."})
		return
	}
	engineID := a.currentEngineID(sessionCookieValue.Value)
	if engineID == "" {
		http.Error(w, "This browsing session is not available.", http.StatusForbidden)
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-NoRav-Profile-Token"))
	expected := a.profileToken(sessionCookieValue.Value, engineID, site)
	if !hmac.Equal([]byte(token), []byte(expected)) {
		http.Error(w, "profile token not allowed", http.StatusForbidden)
		return
	}
	if a.state == nil {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"state": nil})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	path := a.state.profilePath(sessionCookieValue.Value, site)
	switch r.Method {
	case http.MethodGet:
		var record profileRecord
		if err := a.state.readEncrypted(path, &record); err != nil {
			if os.IsNotExist(err) {
				writeJSON(w, http.StatusOK, map[string]any{"state": nil})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "The saved website profile could not be read."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"state": record.State, "updatedAt": record.UpdatedAt})
	case http.MethodPut:
		var input profileWrite
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPersistedProfileBytes+4096))
		if err := decoder.Decode(&input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Invalid profile snapshot."})
			return
		}
		state, err := validateProfileState(input.State)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errProfileTooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		record := profileRecord{Site: site, UpdatedAt: time.Now().UTC(), State: state}
		if err := a.state.writeEncrypted(path, record); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "The website profile could not be saved."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		if err := a.state.deleteProfile(sessionCookieValue.Value, site); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "The website profile could not be removed."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

var errProfileTooLarge = errors.New("profile snapshot is too large")

func validateProfileState(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || !json.Valid(raw) {
		return nil, errors.New("profile snapshot must contain valid JSON")
	}
	if len(raw) > maxPersistedProfileBytes {
		return nil, errProfileTooLarge
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("profile snapshot must be a JSON object")
	}
	cleaned := make(map[string]json.RawMessage, len(fields))
	for name, value := range fields {
		if !allowedProfileFields[name] {
			return nil, errors.New("profile snapshot contains an unsupported field")
		}
		cleaned[name] = value
	}
	return json.Marshal(cleaned)
}
