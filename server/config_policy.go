package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

func canonicalOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("only HTTP and HTTPS origins are allowed")
	}
	if u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(u.Host, " /\\@") {
		return "", errors.New("origin must not contain credentials, a path, a query, or a fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("origin must not contain a path")
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", errors.New("origin must contain a host")
	}
	if strings.Contains(hostname, ":") {
		ip, parseErr := netip.ParseAddr(hostname)
		if parseErr != nil || !ip.Is6() {
			return "", errors.New("origin contains an invalid IPv6 host")
		}
		hostname = ip.String()
	}
	port := ""
	if rawPort := u.Port(); rawPort != "" {
		value, parseErr := strconv.Atoi(rawPort)
		if parseErr != nil || value < 1 || value > 65535 {
			return "", errors.New("origin contains an invalid port")
		}
		defaultPort := 80
		if scheme == "https" {
			defaultPort = 443
		}
		if value != defaultPort {
			port = strconv.Itoa(value)
		}
	}
	host := hostname
	if port != "" && strings.Contains(hostname, ":") {
		host = "[" + hostname + "]:" + port
	} else if port != "" {
		host += ":" + port
	} else if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	return scheme + "://" + host, nil
}

func parseOriginList(raw string) ([]string, error) {
	var output []string
	seen := make(map[string]bool)
	for _, item := range strings.Split(raw, ",") {
		if strings.TrimSpace(item) == "" {
			continue
		}
		origin, err := canonicalOrigin(item)
		if err != nil {
			return nil, fmt.Errorf("invalid browser origin %q: %w", strings.TrimSpace(item), err)
		}
		if !seen[origin] {
			seen[origin] = true
			output = append(output, origin)
		}
	}
	return output, nil
}

func parsePublicProxyOrigin(raw string) (*url.URL, error) {
	origin, err := canonicalOrigin(raw)
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return nil, errors.New("invalid public proxy origin")
	}
	return parsed, nil
}

func parseSameSite(raw string, secure, partitioned bool) (http.SameSite, error) {
	var sameSite http.SameSite
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "strict":
		sameSite = http.SameSiteStrictMode
	case "lax":
		sameSite = http.SameSiteLaxMode
	case "none":
		sameSite = http.SameSiteNoneMode
	default:
		return 0, errors.New("NORAV_COOKIE_SAMESITE must be strict, lax, or none")
	}
	if sameSite == http.SameSiteNoneMode && !secure {
		return 0, errors.New("SameSite=None requires NORAV_SECURE_COOKIE=true or TLS")
	}
	if partitioned && sameSite != http.SameSiteNoneMode {
		return 0, errors.New("partitioned cookies require SameSite=None")
	}
	return sameSite, nil
}

func normalizeCookieDomain(raw string) (string, error) {
	domain := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "."))
	if domain == "" {
		return "", nil
	}
	if strings.ContainsAny(domain, " /\\:@?%") || strings.HasPrefix(domain, "-") || strings.HasSuffix(domain, "-") || strings.Contains(domain, "..") {
		return "", errors.New("invalid cookie domain")
	}
	if _, err := netip.ParseAddr(domain); err == nil {
		return "", errors.New("cookie domains cannot be IP addresses; use host-only cookies for direct IPv4")
	}
	if !strings.Contains(domain, ".") {
		return "", errors.New("cookie domain must contain a registrable domain")
	}
	return domain, nil
}

func persistAccessKey(path, key string) error {
	if err := writeFileAtomic(path, []byte(key+"\n"), 0o600); err != nil {
		return fmt.Errorf("save access key: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("secure access key: %w", err)
	}
	return nil
}
