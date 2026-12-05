# NoRav proxy backend — full audit, issue map, and target architecture

This document is the complete investigation of the NoRav repository with a focus on the proxy
backend (Go gateway + TypeScript/Hammerhead engine). It contains:

1. [Verdict on the headline requirements](#1-verdict-on-the-headline-requirements)
2. [Architecture as built](#2-architecture-as-built)
3. [Issue register](#3-issue-register) — every wrong/broken thing found, with file references
4. [Vercel free-hobby feasibility](#4-vercel-free-hobby-feasibility)
5. ["Never detected as a bot" — analysis and plan](#5-never-detected-as-a-bot--analysis-and-plan)
6. [Persistent per-user / per-session storage design](#6-persistent-per-user--per-session-storage-design)
7. [Target architecture (Go backend, direct IPv4)](#7-target-architecture-go-backend-direct-ipv4)
8. [Roadmap](#8-roadmap)
9. [How this was verified](#9-how-this-was-verified)

---

## 1. Verdict on the headline requirements

| Requirement | Verdict | Why |
|---|---|---|
| Fully hostable on Vercel free hobby | **Not possible** with this (or any) stateful proxy | Vercel functions cannot bind ports, cannot hold WebSockets, have read-only ephemeral filesystems, hard request/response caps, and stateless cold-start instances. A web proxy that must hold a per-user browsing session (Hammerhead session + cookie jars + storage) is a long-lived TCP service. See §4. |
| Fully accessible via direct IPv4 | **Possible**, but requires a long-lived host (VPS) + optional free edge in front | A VPS with a native IPv4 (Oracle Always Free VM, Google e2-micro, a cheap Hetzner/KVM box) + nginx/Caddy is the only realistic way to expose custom ports 7845/8099 and WebSockets. See §7. |
| "Real opening a full website through another page" that fully works | **Largely implemented** via the Hammerhead engine path; the legacy in-Go rewrite path is dead/broken (see C1) and needs removal or repair | The live path (dashboard → `POST /api/proxy/session` → engine URL in an iframe) is the right design. Remaining fidelity gaps are listed in §5. |
| Never detected as a bot | **Not guaranteeable.** A meaningful, bounded improvement is possible (TLS/H2 impersonation in Go, header realism, residential exit option). "Never" is not an achievable engineering spec — see §5 for what is. | The current stack is *detectably not a browser*: Node's TLS stack + HTTP/1.1-only egress + Hammerhead's injected scripts + datacenter IP. |
| Preserve cookies per user and per session | **Partially implemented and correct in principle** (per-session `http.CookieJar` in Go, per-session jar in Hammerhead), but **not persistent** — everything lives in RAM and is lost on restart | See §6. |
| Persistent local storage, logins, sessions, object storage, website storage | **Not implemented at all today.** `localStorage`/`IndexedDB`/Cache Storage are browser-side on the single shared proxy origin — shared by *all* proxied sites and lost on browser clear. Design in §6. | |
| Store passwords and load them without security vulnerabilities | **Must not be done as specified.** Storing destination-site passwords in a proxy is an indefensible liability; no design "without vulnerabilities" exists for it. Use OS/browser password managers and passkeys. Cookies and site storage *can* be persisted securely (§6). | |

Backend language: **keep Go** (it is already the gateway, the ecosystem for TLS/H2 browser
impersonation (`utls`/`tls-client`) exists in Go, and the deployment tooling already targets Go).
Rust is viable for a future rewrite of the rewriting engine but would not remove the Node/Hammerhead
dependency faster than porting the engine to Go. Details in §7.

---

## 2. Architecture as built

```
Browser
 ├─ https://host:7845  (dashboard, React SPA)          ── nginx ──► 127.0.0.1:17845  Go uiServer
 └─ https://host:8099  (proxied sites in iframe)       ── nginx ──► 127.0.0.1:17899  Go proxyServer
                                                                       │ handleEngineProxy (auth + reverse proxy)
                                                                       ▼
                                                            127.0.0.1:17860  Hammerhead proxy (server1)
                                                            127.0.0.1:17861  Hammerhead cross-domain (server2)
                                                            127.0.0.1:17862  engine control API (POST /session, /revoke)
```

Live browsing flow:

1. `POST /api/proxy/session` (same-origin, session cookie) → Go validates the destination
   (`validateTargetURL`) → forwards `{sessionKey, target}` to the engine control port with
   `X-NoRav-Internal-Token`.
2. Engine `SessionRegistry.createOrGet(sessionKey)` reuses one Hammerhead session per NoRav session;
   `proxy.openSession()` returns a URL of the form `https://host:8099/<engineId>/<destination>`.
3. Go validates the returned URL (`validEngineURL`) and stores `engineID` on the session.
4. The iframe on the proxy origin loads the engine URL. Every sub-resource request re-enters
   `handleEngineProxy`, which checks the session cookie and the engine-ID binding before proxying to
   Hammerhead, which rewrites HTML/CSS/JS and manages destination cookies in a per-session jar.

Trust boundaries that are correct today:

- Dashboard origin (7845) and proxy origin (8099) are separate browser origins, so proxied pages
  cannot read the dashboard DOM/storage. Cookies are host-only but shared across ports on the same
  host — deliberately used so the iframe on 8099 carries the `HttpOnly` session cookies.
- `stripNoRavCookies` prevents NoRav's own cookies from leaking to destination sites.
- Destination validation (ports 80/443/8080/8443, public IPs only) exists in **both** the Go gateway
  (`validateTargetURL` + `safeDialer` with post-DNS re-check) and the engine (`parseDestination` +
  `dns-guard` DNS/`connect` hook). This is genuinely well done.
- Engine control API is loopback-only and requires a timing-safe-compared token.

---

## 3. Issue register

Severity: **P0** broken/insecure in the live path · **P1** significant bug or gap · **P2** minor ·
**P3** hygiene/doc drift. Status: **FIXED** (changed in this commit) · **OPEN** · **BY-DESIGN**.

### A. Security

| ID | Sev | Status | Where | Issue |
|---|---|---|---|---|
| S1 | P0 | **FIXED** | `server/engine_gateway.go` (was L248), `proxy-engine/src/config.ts` | The engine control token *was* `hex(sha256("norav-cookie-signing:"+key))` — i.e. **the cookie HMAC signing key itself**, sent as `X-NoRav-Internal-Token` on every engine call. Anything that observed it (loopback sniffer, engine log, core dump) could forge `norav_auth` cookies forever. Now domain-separated: `sha256("norav-internal-control:"+key)`, derived independently in Go and TS (test: `TestInternalControlTokenIsDomainSeparatedFromCookieKey`). |
| S2 | P0 | **FIXED** | `server/metrics.go` | `/api/metrics` treated *any loopback peer* as trusted. Behind nginx every public request arrives from 127.0.0.1, so **the metrics endpoint (top client IPs, hosts, request counts) was world-readable** on the dashboard port. Now a forwarded request (X-Forwarded-For present) must carry a session or `NORAV_METRICS_TOKEN` (test: `TestMetricsRejectsForwardedLoopbackWithoutAuth`). |
| S3 | P1 | OPEN | `server/auth.go` `sameOrigin()` | A request with **no `Origin` header passes** the same-origin check on every state-changing endpoint (login, logout, admin PIN, session actions). Browsers send `Origin` cross-site, and `SameSite=Strict` cookies limit exploitation, but this should require `Origin`/`Sec-Fetch-Site ∈ {same-origin, none}` for mutations instead of trusting absence. |
| S4 | P1 | OPEN | `server/auth.go` `rotateSession` | Refresh tokens are strict single-use and rotated on **every** `GET /api/auth/session`. Two tabs (or a dashboard + a friend page) refreshing concurrently race: the loser's token is stale → user is logged out. Also **no reuse detection**: a stolen refresh token that fails comparison does not invalidate the session. Recommended fix (deliberately not applied because `auth_test.go` codifies the strict semantics): keep the previous token valid for a ~60 s grace window, and *delete the session* when a token older than that is presented. |
| S5 | P2 | OPEN | `server/auth.go` `signAuth`/`isAuthenticated` | The `norav_auth` cookie is `HMAC(cookieKey, expiry)` only — not bound to the session ID or device. Any valid auth cookie is valid for any `norav_sid`. Bind it: `HMAC(cookieKey, sid‖expiry‖deviceHash)`. |
| S6 | P2 | OPEN | `server/friends.go` `handleAdminFriends` | The admin API returns **raw session IDs** (which are the session cookie values) for all sessions. Any leak of the JSON (logs, screen share, XSS in the dashboard) is instant impersonation of every user. Return opaque handles and resolve them server-side. |
| S7 | P2 | OPEN | `server/engine_gateway.go` `isHammerheadRuntimeRoute` | Hammerhead's shared runtime routes (`/hammerhead.js`, `/task.js`, `/messaging`, workers) are served to **any authenticated session** without engine-ID binding. That matches Hammerhead's model, but `/messaging` is a shared transport between frames of *different* sessions; verify it cannot cross sessions (upstream property of hammerhead 31.7.8, not of this repo). |
| S8 | P1 | OPEN | engine (`session.ts`, storage model) | All proxied sites share **one browser origin** (the proxy origin), so `localStorage`, `IndexedDB`, `document.cookie` (post-rewrite aside), Cache Storage and service-worker state of *different destination sites are visible to each other*. A malicious site opened through NoRav can read the stored data of every other site the user visited. This is the single biggest "exposes security vulnerabilities" problem in the current design. Fix: per-origin storage virtualization (§6). |
| S9 | P2 | **FIXED** | `server/proxy.go` `handleProxyOptions` | The CORS preflight checked the browser `Origin` port against the **internal listen ports** (`portOf(uiAddr)` = 17845/17899 behind TLS termination) — it could never match the public ports. Now checks public ports (`NORAV_PUBLIC_UI_PORT`, `NORAV_PUBLIC_PROXY_PORT`), the request host port, and the listen ports, and rejects non-http(s) schemes. |
| S10 | P2 | OPEN | `server/friends.go` `hashFriendPIN` | Friend PINs are stored as `HMAC(cookieKey, "norav-friend-pin:"+pin)` with a **known prefix key** and no salt; the PIN space is small, so `data/friend-access.json` leaks permit fast offline brute force. Use Argon2id with a random salt (or at least a random pepper stored beside the hash). |
| S11 | P3 | OPEN | `server/friends.go` | `data/friend-access.json` path is relative to the process CWD while the access key honors `NORAV_ACCESS_KEY_FILE`; a working-directory change splits security state across directories. |
| S12 | P2 | BY-DESIGN | `server/network.go` | `validateTargetURL`/`safeDialer` SSRF protections are solid (scheme/port allowlist, hostname blocklist, literal-IP checks, **post-DNS resolution re-check before dial** — the important one). One residual: DNS rebinding between `LookupNetIP` and `dial` is avoided because the dialer dials the *resolved IP*, not the name — correct. Keep. |

### B. Correctness / logic

| ID | Sev | Status | Where | Issue |
|---|---|---|---|---|
| C1 | P1 | OPEN | `server/proxy.go`, `server/rewrite.go`, `server/js_rewrite.go`, `server/bridge.js`, `server/websocket.go` | **Dead code that is also wrong.** `handleProxy`, `handleProxyOptions`, `handleWebSocket` are never registered in `main.go`; nothing routes to them. Worse, `rewrite.go`'s `proxiedURL` rewrites links to `/proxy?url=…`, a route that does not exist, and `handleProxy`'s `X-NoRav-*` header contract matches nothing in the frontend. The Go regex/goquery rewriter cannot handle SPAs, `fetch`, dynamic imports, workers, or WebSockets anyway. Decide: delete the whole legacy path (recommended — the engine is the rewrite layer) or register and maintain it as a degraded fallback. |
| C2 | P1 | **FIXED** | `server/engine_gateway.go` `validEngineURL` | For a public proxy on port 443/80, `url.Parse` drops the default port, so `parsed.Host == "host"` could never equal `net.JoinHostPort(hostname, "443")` → every engine URL rejected. Default-port candidates are now accepted (test: `TestValidEngineURLAcceptsDefaultPublicPort`). |
| C3 | P1 | **FIXED** | `server/auth.go`, `server/main.go` | The in-memory `sessions` map was only cleaned when the same cookie value showed up again: abandoned sessions accumulated **without bound** (memory leak; every login, including friend PIN logins, adds one). Added `sweepExpiredSessions` + a 5-minute janitor goroutine (test: `TestSweepExpiredSessionsRemovesOnlyExpired`). |
| C4 | P2 | **FIXED** | `server/engine_gateway.go` | README claims "per-IP concurrency limiting", but `requestLimiter` was only wired into the dead `handleProxy`. The live engine path now enforces it (64 concurrent requests per client IP, `Retry-After: 2`). |
| C5 | P2 | OPEN | `proxy-engine/src/session.ts` `getIframePayloadScript` | Returns `""`, disabling Hammerhead's iframe instrumentation. Anything a site does inside nested iframes (ads, embedded players, OAuth popups in iframes, payment fields) silently runs un-rewritten. Verify this is intentional; if it was a workaround, track the real fix. |
| C6 | P2 | OPEN | `proxy-engine/src/session.ts` | `handleFileDownload` and `handleAttachment` are no-ops — file downloads from proxied sites are silently dropped. If "object storage" (§6) is added, this is where downloads should land in the vault. |
| C7 | P2 | OPEN | `proxy-engine/src/proxy-server.ts` `restrictHammerheadBindAddress` | Only rewrites `server.listen(port)` calls with a single numeric argument to force the loopback bind. If Hammerhead ever calls `listen(port, host)`, its internal listeners could bind publicly, breaking the loopback-only claim. Add a post-listen assertion that `server.address().address` is 127.0.0.1. |
| C8 | P3 | OPEN | `proxy-engine/src/proxy-server.ts` `applyPublicOrigin` | Mutates Hammerhead's `server1Info`/`server2Info` internals after `start()`. Works against the pinned `testcafe-hammerhead@31.7.8` but will silently break on upgrades. Guard with a shape check and a startup assertion on the generated URL. |
| C9 | P3 | OPEN | `server/config.go` vs `proxy-engine/src/config.ts` | The default key-file path is CWD-relative in Go (`./data/access.key`) but package-relative in the engine (`../../../data/access.key`). They agree only when the process CWD is the repo root (true for the shipped systemd units). Make both honor one absolute default. |
| C10 | P3 | OPEN | config naming | `NORAV_ENGINE_PROXY_ADDR` (Go's target) and `NORAV_ENGINE_PROXY_PORT` (the engine's listener) configure the same wire pair with independent names; a mismatch produces a silent 502 wall. Derive one from the other or validate at startup with a health check against `GET /health`. |
| C11 | P3 | OPEN | `server/main.go` | The Go gateway never verifies the engine is up at boot (only per-request failure). A `GET /health` readiness check with retry at startup would convert confusing 502s into one clear log line. |
| C12 | P3 | OPEN | `server/proxy.go` `handleProxy` (dead path) | Even if re-enabled, this path double-manages cookies: it keeps a per-session `http.CookieJar` **and** passes `Jar: sess.jar` while also forwarding request headers — plus the `Content-Length`/`Content-Encoding` handling around `io.LimitReader` fallbacks writes bodies that can exceed the rewritten `Content-Length`. Another reason to delete it (C1). |
| C13 | P3 | BY-DESIGN | `server/auth.go` `handleAuthSession` | Rotation happens on every call (see S4). If kept, at minimum avoid rotating when the session was created < 1 s ago to reduce login double-set-cookie races. |

### C. Documentation drift

| ID | Sev | Status | Where | Issue |
|---|---|---|---|---|
| D1 | P3 | OPEN | `README.md` | Self-contradictory TLS story: the top says the VDS deployment exposes "a trusted HTTPS hostname" via Nginx, later "**Important:** the current VDS deployment is HTTP, not HTTPS". One of these is wrong; the nginx config implies HTTPS on 7845/8099. |
| D2 | P3 | **FIXED** | `README.md` config table | Missing `NORAV_PUBLIC_UI_PORT` (added for S9). |
| D3 | P3 | OPEN | `README.md` | Claims "per-IP counters, recent request events … Per-IP concurrency limiting" as of today — true only after C4's fix; "streaming media responses" works through the engine, not the legacy path. |

### D. Test / tooling

| ID | Sev | Status | Where | Issue |
|---|---|---|---|---|
| T1 | P2 | OPEN | `proxy-engine/tests/proxy-server.integration.test.ts` | The "integration" test fetches the real `https://example.com/` through the Hammerhead proxy. In any sandbox without general internet egress it fails (`502 !== 200`) even though the code is correct. Serve the fixture from a local `http` server (and add one DNS-guard negative case) so `engine:test` is hermetic. |
| T2 | P3 | OPEN | `server/go.mod` | Requires `go 1.27.1`; environments with older toolchains and no access to the Go toolchain module proxy cannot build (this sandbox had to mirror `golang.org/x/*` to GitHub to verify). Not a code bug — pin a bootstrap strategy or document the toolchain requirement. |
| T3 | P3 | OPEN | repo root | No CI config in-repo; `bun run engine:check` + `go test -race ./...` are documented but not enforced. |

---

## 4. Vercel free-hobby feasibility

Requirement: "fully hostable on Vercel free hobby". Checked constraint by constraint against what
this backend is:

| Vercel constraint | NoRav need | Result |
|---|---|---|
| Functions only; **no custom listening ports** (80/443 of their edge only) | Dashboard on 7845, proxy on 8099 as **separate origins** (the isolation model depends on it) | ✗ Vercel gives one origin per deployment/domain; two ports on one host do not exist. The whole security model (S8 mitigation, cookie sharing across ports) is built on this. |
| No persistent TCP servers, **no WebSockets** in serverless functions | Streaming responses, WebSockets (live sites), long polling | ✗ WebSocket proxying is impossible on Vercel Functions. |
| Execution time cap (Hobby: seconds-to-a-minute class, even with Fluid Compute) | Rewriting a 5–16 MB HTML page + upstream fetch can take tens of seconds; sessions live for days | ✗ |
| **Read-only, ephemeral filesystem** (`/tmp` only, per instance) | `data/access.key`, `data/friend-access.json`, future vault (§6) | ✗ All state must move to an external database; "object storage, website storage" needs paid-ish managed stores. |
| Stateless, horizontally shuffled instances | Hammerhead `Session` objects, per-session cookie jars, `sessions map` are **process RAM** | ✗ Every request could land on a different instance; sessions would need a full serialization redesign of Hammerhead. |
| No io_uring, no systemd, no custom TLS certs, Node/Go runtime images only | `rio`/io_uring, `NORAV_TLS_*`, engine + gateway as two daemons | ✗ |
| Outbound egress from Vercel/AWS IP ranges | "Never detected as a bot" | ✗ These ranges are among the most heavily flagged by PerimeterX/Kasada/DataDome/Cloudflare. Detection would be *worse* than a small VDS. |
| Request body ≤ ~4.5 MB, response limits | 32 MB body cap configured in Go for uploads through the proxy | ✗ |

**Conclusion:** hosting the *proxy* on Vercel free hobby is impossible without gutting the product
(WebSockets gone, state externalized, one origin, minutes-scale timeouts, flagged IPs). What *can*
live on Vercel: the **dashboard SPA + its small JSON API** if the API's session store moves to e.g.
Vercel KV/Postgres and the proxy engine lives elsewhere. That split is described in §7 as "Plan B".
The recommended shape stays: one small VPS for both processes (§7).

"Free proxies" for direct IPv4: be careful. Open/free HTTP(S) proxies and free VPN exits (a) are on
every bot blocklist, (b) terminate TLS (they can read/modify traffic — the exact "security
vulnerability" the requirement forbids), (c) break cookie/`SameSite`/IP-stability heuristics that
logins rely on (Google/Microsoft will challenge logins from rotating proxy IPs). If an extra hop is
wanted for IP reputation, use a **paid residential/ISP exit** for the *engine's outbound* traffic
only, and keep the inbound edge a real VPS address.

---

## 5. "Never detected as a bot" — analysis and plan

Honest framing: no proxy can promise "never". Anti-bot systems (Cloudflare, Kasada, PerimeterX,
DataDome, Akamai BMP) score dozens of signals, several of which are outside a proxy's control
(behavioral biometrics, TLS session resumption history, IP history). The achievable goal is:
**a browser-consistent fingerprint so that automated "is this a browser?" checks pass**, and graceful
degradation where they don't. Ranked by impact:

1. **TLS + HTTP/2 fingerprint (biggest single win).** Today every destination sees Node's TLS
   ClientHello (JA3/JA4 = Node) and **HTTP/1.1 only** (Hammerhead is started with
   `disableHttp2: true`, and the Go TLS config advertises only `http/1.1`). No Chrome ever looks like
   that. Fix in Go: fetch destination traffic through
   [`bogdanfinn/tls-client`](https://github.com/bogdanfinn/tls-client) or
   `refraction-networking/utls` with a Chrome ClientHello spec **plus** matching HTTP/2
   SETTINGS/WINDOW_UPDATE/priority framing. This is also the main argument to move upstream fetches
   (or eventually the whole engine) into Go (§7).
2. **Header realism.** Preserve a real browser's header *order* and set: `sec-ch-ua`,
   `sec-ch-ua-mobile`, `sec-ch-ua-platform`, `sec-fetch-*`, `Accept-Language`,
   `Accept-Encoding: gzip, deflate, br, zstd` in Chrome's order. The dead Go path currently
   **strips all `sec-fetch-*`/`access-control-*`** headers (in `copyRequestHeaders`) — a negative
   signal if it is ever revived. `Origin-Agent-Cluster: ?0` forced on *every* response
   (`normalizeProxyResponseHeaders`) is also non-standard; scope it to documents only.
3. **Hammerhead's visible fingerprints.** Injected `hammerhead.js`/`task.js`, `!`-descriptor URLs,
   `window.__NORAV_ORIGINAL_URL__`, `postMessage({type:'norav:navigation'})`, missing service
   workers (`bridge.js` disables registration), rewritten `document.cookie`. Sites that actively
   probe the environment can see the seams. Mitigations: (a) serve Hammerhead scripts with the
   destination's `Content-Type`/caching, (b) neutralize the probes that only *detect* proxying
   without breaking pages, (c) accept that determined server-side detection (comparing server-side
   session state with client claims) cannot be fully defeated.
4. **IP reputation.** A small VDS IP is "datacenter, low history". Free for the inbound edge:
   Cloudflare in front of port 7845/8099 gives you Cloudflare's IP space and HTTP/3, at the cost of
   Cloudflare seeing the proxied content (their ToS also restricts using CF as a pure proxy for
   arbitrary traffic). For destinations that block datacenter IPs, an ISP/residential egress for
   outbound fetches is the only real fix (§4).
5. **Environment consistency inside the iframe.** `window.top !== window.self`, shared
   `localStorage` across sites (S8), `navigator.plugins`, `screen`/`outerWidth` of the frame, and
   `document.hasStorageAccess()` all betray an embedded proxy. The storage virtualization in §6 fixes
   the worst of these; the rest are small payload-script patches in
   `NoRavSession.getPayloadScript`.
6. **Cookies/`SameSite`/CHIPS.** Destination cookies currently live server-side in Hammerhead's jar;
   partitioned cookies (CHIPS), `SameSite` transitions on top-level redirects, and `__Host-`/`__Secure-`
   prefixes need explicit mapping when persistence (§6) is added.

Also relevant to "just a human using the web": WebRTC, Service Workers, `window.open` flows, file
downloads (C6) and client certificates cannot be proxied faithfully — document these as known
limitations (the README already does, partially).

---

## 6. Persistent per-user / per-session storage design

What must be preserved, and where it lives today:

| Data | Today | Target |
|---|---|---|
| Destination cookies | In RAM: Hammerhead session jar (engine) + `http.CookieJar` (Go, dead path) | Persistent, per (user, browsing-session, site-origin), encrypted at rest |
| `localStorage` / `sessionStorage` | Browser-side on the **shared proxy origin** (S8) — one bucket for all sites, wiped with the browser profile | Virtualized per site-origin, persisted server-side, decrypted only for that origin |
| IndexedDB / Cache Storage / OPFS | Same shared-origin problem | Virtualized; opaque blobs per origin in the vault |
| Object storage (downloads, uploads) | Silently dropped (C6) | Per-user file store with quotas and TTL; download endpoint that streams from the vault |
| Logins / sessions on destination sites | Lost on engine restart (Hammerhead session GC after 30 days of *engine* life only) | Persist the jar so "stay logged in" survives restarts |
| **Site passwords** | n/a | **Do not store.** Proxy-side password vaults turn every proxy bug or host compromise into a full credential breach of every site the user touches. Use the OS/browser password manager and passkeys; NoRav should *host* the site's own login flow, not replay credentials. |

Design (Go-side, works on a VDS today and on managed stores later):

- **Keys.** Per user: `KEK = Argon2id(userSecret, salt)`; per record: random `DEK`, wrapped by the
  KEK; payload encrypted with AES-256-GCM (or XChaCha20-Poly1305), AAD = `user‖session‖origin‖key`.
  The access key/`norav_sid` never leaves the gateway; the engine gets short-lived per-origin
  capability tokens, not the KEK.
- **Namespacing.** Every record is keyed `(user_id, browsing_session_id, origin)` where `origin` is
  the *destination* origin. The payload script (`getPayloadScript`) intercepts
  `localStorage`/`sessionStorage`/`indexedDB`/`document.cookie`/Cache API and routes through
  Hammerhead's message channel to the engine, which reads/writes the origin's slice of the vault.
  That simultaneously fixes S8 (cross-site storage leakage) and creates persistence.
- **Isolation rules.** A page may only ever touch its own origin's slice; `document.cookie` merges
  the destination jar (with correct attributes) with an empty NoRav jar; downloads land in the vault
  and are offered via an authenticated dashboard route.
- **Store.** VDS: SQLite (pure-Go driver, `modernc.org/sqlite`) in `data/vault.db`, WAL mode, with a
  background compaction and per-origin LRU quota (e.g. 5 MB storage + 200 cookies per origin,
  500 MB per user). Serverless variant: Vercel Postgres/Turso for metadata + Vercel Blob/R2 for
  IndexedDB/OPFS blobs — only relevant for Plan B (§7).
- **Retention/abuse.** TTL on sessions, explicit "forget site" action, export/import (encrypted
  archive), and clear separation between owner and friend (PIN) roles — friends get their own vault
  namespace and cannot read the owner's.
- **Threat model to state explicitly in the README:** the host operator can read vault ciphertext
  and, while a session is active, could in principle read plaintext from process memory; XSS in a
  proxied page runs with that page's origin's privileges only (that is the *point* of per-origin
  slices); a compromised dashboard origin would be catastrophic — which is exactly why the two-origin
  split (7845 vs 8099) and `HttpOnly` cookies must stay.

---

## 7. Target architecture (Go backend, direct IPv4)

**Language: Go, and consolidate on it.** Reasons: the gateway, auth, SSRF guard, TLS and observability
already exist in Go and are good; Go has the exact impersonation tooling this product needs
(`utls`, `tls-client`, `quic-go` for HTTP/3 egress later); deployment is one static binary + one
Node sidecar. Rust would be a rewrite with no capability gain unless Hammerhead is also replaced,
and the mature rewriting engine is the hard part. Concretely:

- **Keep** Go gateway (`server/`) as the public face: auth, sessions, vault, validation, metrics.
- **Move destination fetching into Go** behind an impersonating transport (Chrome JA4 + H2
  fingerprint), and keep Hammerhead for DOM/JS rewriting in the near term; the engine asks Go's
  fetch service over loopback instead of dialing with Node. This kills detection point #1 without
  rewriting the rewriter.
- **Later (optional, Rust-friendly):** the rewriting engine itself (HTML/CSS/JS URL rewriting +
  storage shims) is the natural Rust target (`html5ever`, `swc` for JS) if Hammerhead's maintenance
  state or its fingerprints become the bottleneck.

**Deployment for direct IPv4 (the "selfhosting + free proxies" plan, done safely):**

```
Internet ── IPv4 ──► VPS (native IPv4; Oracle Always Free / e2-micro / cheap KVM)
                       nginx or Caddy: TLS 7845 (dashboard) + 8099 (proxy), WebSocket upgrade, HSTS
                       Go gateway  127.0.0.1:17845 / 17899
                       Engine      127.0.0.1:17860 / 17861 / 17862 (loopback only)
                       data/       vault.db + access.key (0600) — backup this dir
```

Optional free edge (Cloudflare) **in front of the dashboard only** for DNS/IPv4 convenience; keep
the proxy port 8099 either direct or also on Cloudflare *with the caveats in §5.4*.

Plan B (if some Vercel usage is mandatory): dashboard SPA + auth API on Vercel with sessions in
Vercel KV/Postgres; proxy engine + vault on the VPS; the dashboard calls the VPS over a
token-authenticated HTTPS API. The Vercel part is then only static hosting + tiny JSON endpoints,
which is what Vercel is actually good at.

---

## 8. Roadmap

1. **Correctness sweep (mostly done in this change):** S1, S2, C2, C3, C4, S9 fixed with tests;
   remaining: delete the legacy path (C1), S3 origin enforcement, S4 refresh grace + reuse
   detection, S5 auth-cookie binding, S6 opaque session handles.
2. **Anti-bot pass:** impersonating Go transport for upstream fetches (§5.1), header-order realism
   (§5.2), payload-script environment patches (§5.5), hermetic engine tests (T1).
3. **Storage vault (§6):** per-origin virtualization of cookies/localStorage/IndexedDB + persistence
   + downloads (fixes S8, C6).
4. **Ops:** engine readiness check (C11), config unification (C9/C10), CI (T3), README truth pass
   (D1).

---

## 9. How this was verified

- Go: `go vet ./...`, `go build ./...`, `go test ./...` — all pass (including four new tests:
  `TestInternalControlTokenIsDomainSeparatedFromCookieKey`, `TestValidEngineURLAcceptsDefaultPublicPort`,
  `TestSweepExpiredSessionsRemovesOnlyExpired`, `TestMetricsRejectsForwardedLoopbackWithoutAuth`).
  The sandbox cannot fetch the `go 1.27.1` toolchain or `golang.org/x/*` directly, so verification ran
  in a scratch copy with the identical sources, `go 1.23`, and `golang.org/x/*` replaced by their
  GitHub mirrors (`github.com/golang/*`, same commits/tags). The repo's `go.mod`/`go.sum` are
  unchanged.
- Engine: `tsc -p proxy-engine/tsconfig.json` (strict) clean; `prettier --check`, `oxlint`,
  `biome check` clean; `node --test proxy-engine/dist/tests/*.test.js` → 29/30 pass. The single
  failure is the pre-existing internet-dependent integration test (T1): this sandbox cannot resolve
  `example.com`; it fails identically before and after these changes.
- Frontend: `tsc -b` clean (unchanged).
