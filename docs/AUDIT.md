# Backend audit and issue map

This audit covers the proxy backend, deployment model, protocol claims, and persistence/security boundaries. Status is relative to this change set.

| # | Area | Issue found | Severity | Status / fix |
|---|---|---|---|---|
| 1 | Build | `server/go.mod` required Go 1.27.1, which was unavailable to the toolchain and made tests/build fail. | Critical | Lowered to the available Go 1.23.4 line, compatible with the current stdlib and dependency APIs. |
| 2 | Deployment | Vercel Hobby cannot host persistent Go/Node listeners, WebSockets, TCP/UDP, or `io_uring`. | Critical constraint | Documented split topology; `vercel.json` builds static Bun/Vite frontend only. Backend remains self-hosted. |
| 3 | Direct IPv4 | Host-only cookies require the dashboard and proxy to share a host; a Vercel domain and raw IP cannot share one. | High constraint | Added parent-domain cookie, SameSite/Partitioned, CORS, and exact-origin configuration; documented shared-domain requirement. |
| 4 | TLS | Manual `tls.NewListener` plus `NextProtos: http/1.1` disabled HTTP/2. | High | Servers now use `ServeTLS` with bundled HTTP/2 and TLS 1.2+; Nginx edge enables HTTP/2. |
| 5 | WebSocket | Custom response tracker could remove optimized interfaces and did not implement `ReadFrom`. | High | Preserved `Hijack`, `Flush`, `Unwrap`; added `ReadFrom` fast path. Reverse proxy uses explicit loopback transport and immediate flushing. |
| 6 | WebSocket/streaming | Per-IP concurrency limiter existed only on the legacy `/proxy` path, not the Hammerhead gateway. | Medium | Added limiter to `handleEngineProxy`. |
| 7 | Reverse proxy | Default transport could inherit environment proxy settings and allocate per-copy buffers. | Medium | Explicit loopback transport, no environment proxy, pooled connections, `BufferPool`, no response-header timeout for upgrades. |
| 8 | Key sync | `NORAV_ACCESS_KEY` did not create/update the key file read by the engine, causing control-token mismatch. | Critical | `loadConfig` always synchronizes the key file atomically with 0600 permissions. |
| 9 | Sessions | NoRav sessions, refresh hashes, engine IDs, and cookie jars were memory-only. | Critical | Encrypted durable session store with opaque filenames; restored on startup and pruned on expiry. |
| 10 | Revocation | Logout/admin revocation deleted Go sessions but left Hammerhead sessions and state alive. | High | Added authenticated `/revoke` control requests, profile-directory removal, and persistent-state updates on all revocation paths. |
| 11 | Persistence | Browser localStorage/sessionStorage/cookies/IndexedDB/Cache Storage were not durable across backend restarts. | High | Encrypted per-user/per-session/per-origin profile vault with debounced bridge sync. |
| 12 | Profile isolation | A page could otherwise spoof another destination origin in a postMessage bridge. | Critical | Go injects an HMAC token bound to SID, engine ID, and canonical destination origin into every document; `/api/profile` verifies it. |
| 13 | postMessage | Navigation payload used wildcard `'*'` target. | High | Exact dashboard origin is configured in the engine and used for navigation and profile messages; dashboard verifies `event.origin` and `event.source`. |
| 14 | CORS | Cross-origin Vercel dashboard could not call the self-hosted API. | High | Exact-origin CORS middleware with credentials, preflight handling, and `Vary`; no wildcard origins. |
| 15 | Cookies | Cookies were always host-only, Strict, and not Partitioned. | High | Added `NORAV_COOKIE_DOMAIN`, `NORAV_COOKIE_SAMESITE`, `NORAV_COOKIE_PARTITIONED`, and validation. Deletion cookies include the same attributes. |
| 16 | Origin checks | `sameOrigin` ignored scheme and only compared `Host`; forwarded headers were trusted from loopback only. | High | Scheme-aware checks, trusted forwarded proto handling, exact configured dashboard origins, and canonical origin parsing. |
| 17 | Engine URL | URL validation always required an explicit public proxy port and could reject default-port origins. | Medium | Added `NORAV_PUBLIC_PROXY_ORIGIN` exact-origin validation and Hammerhead descriptor handling. |
| 18 | Shared runtime routes | Hammerhead runtime routes bypassed per-engine ID checks. | Medium risk accepted | Still authenticated; documented as shared runtime resources. Binding them further requires engine-specific protocol changes. |
| 19 | SSRF | DNS rebinding/private-address bypass was possible if only initial URL validation was used. | Critical | Go and Node both validate literal IPs, DNS results, and socket connects; metadata/reserved ranges remain blocked. |
| 20 | Control API | A `Transport` was allocated for every session request. | Low | Shared authenticated control client with pooled loopback connections. |
| 21 | Friend security | State path was hard-coded to `data`, ignoring new state directory. | Low | `NORAV_STATE_DIR`-aware friend security file with 0700/0600 permissions. |
| 22 | Observability | Response byte counting could bypass fast copy paths. | Low | `ReadFrom` counts bytes while delegating to underlying `ReaderFrom`. |
| 23 | Protocol claims | Raw TCP/UDP, WebRTC, WebTransport/QUIC/HTTP3 were requested as if HTTP rewriting could support them. | Impossible | Explicit protocol matrix and relay requirement documented. No false claim of support. |
| 24 | Bot detection | "Never detected as a bot" cannot be guaranteed and can involve evasion. | Impossible | Documented as unsupported; NoRav focuses on faithful browsing, isolation, and not leaking NoRav credentials. |
| 25 | Full site compatibility | Service workers, strict origin APIs, pinning, extensions, hard-coded origins, and password managers cannot be fully virtualized. | Inherent | Documented; service workers remain disabled and compatibility boundaries are explicit. |
| 26 | Vercel functions | Serverless functions have execution limits and no persistent WS/TCP/UDP sessions. | Critical constraint | Hobby deployment is static-only; backend stays on the self-hosted origin. |
| 27 | HTTP/3 | Go stdlib and Node Hammerhead do not transparently support QUIC. | Inherent | Edge can negotiate HTTP/2; HTTP/3 requires a QUIC-capable relay and is not claimed. |
| 28 | Anti-leak | NoRav auth/session/refresh/device cookies could be forwarded to Hammerhead. | Critical | Director strips all NoRav cookies and profile token cookie before the engine; engine sees only destination cookies. |
| 29 | Response policy | COOP/COEP/CORP/HSTS/Alt-Svc can break a shared proxy origin or leak edge policies. | Medium | Normalization removes invalid isolation headers and forces site-keyed `Origin-Agent-Cluster`. |
| 30 | CSP | Frame-ancestors and X-Frame-Options prevent embedding. | Medium | Removed/rewritten while preserving other CSP directives and rate-limit headers. |
| 31 | Body limits | Profile snapshots could otherwise grow without bound. | Medium | 2 MiB encrypted profile cap, HTML injection cap, JSON field allowlist, and best-effort IndexedDB/Cache size caps. |
| 32 | Key/state permissions | Secrets could be written with permissive modes. | High | Atomic writes, 0700 directories, 0600 files, and encrypted state blobs. |
| 33 | Tests | Existing tests did not cover new state/profile/origin behavior. | Medium | Added Go and engine regression tests for state, profile tokens, CORS/origins, protocol headers, and bridge-origin binding. |

## Remaining known limitations

- Hammerhead destination cookies are still owned by the engine's in-memory session object. The durable profile vault restores browser-visible storage and cookies, but a full server-side dump of Hammerhead's internal cookie jar is not exported by this version.
- WebRTC, raw TCP/UDP, WebTransport/QUIC, arbitrary socket protocols, and browser password-manager credentials require separate trusted relays or native/browser APIs. They are out of scope for an HTTP rewriting proxy.
- Cross-site Vercel dashboards depend on browser support for `SameSite=None; Secure; Partitioned` cookies. Some browsers or privacy settings can still block them.
- Destination anti-bot systems, certificate pinning, service workers, and hard-coded absolute origins can still fail. No proxy can guarantee universal compatibility or non-detection.
