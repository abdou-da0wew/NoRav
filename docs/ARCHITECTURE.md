# NoRav architecture decisions

This repository keeps the existing architecture. No rewrite to a serverless-only stack or to Rust is introduced:

- **Bun** remains the package manager and frontend build runtime. React 19 + Vite remains the dashboard.
- **Go** remains the authentication, policy, TLS, observability, state, and public gateway service. Rust is not required; replacing Go would remove the existing `io_uring` path and rewrite the gateway for no deployment benefit.
- **TypeScript/Node.js + TestCafe Hammerhead** remains the destination-rewriting sidecar. This is the component that makes a full website work inside another page; a plain HTTP reverse proxy cannot do that.
- The dashboard and proxied pages remain **separate browser origins**. In the self-hosted deployment they are two ports on the same hostname. A Vercel-hosted dashboard uses a shared parent-domain cookie and exact-origin CORS/`postMessage` allowlists.
- The Go gateway and engine bind to loopback in production. Nginx or another trusted TLS edge exposes them publicly. Direct IPv4 access requires a trusted IP-address certificate or a TLS reverse proxy; plain HTTP over an untrusted network is not safe.

## Runtime topology

```text
Browser dashboard origin  --->  Nginx/Vercel static edge  --->  Go UI gateway (loopback)
                                      |
                                      +--- /api/profile, /api/proxy/session, auth, metrics

Browser proxy origin     --->  Nginx TLS edge            --->  Go proxy gateway (loopback)
                                                               |
                                                               +--- pooled HTTP/1.1 reverse proxy
                                                                    |
                                                                    +--- Hammerhead engine (loopback)
                                                                         |
                                                                         +--- destination HTTP(S)/WS(S)
```

The Go process owns two listeners: the dashboard/API origin and the proxy origin. The TypeScript engine owns three loopback listeners: Hammerhead proxy, cross-domain port, and authenticated control API. The control API is protected by a shared token derived from the access key and is reachable only from loopback.

## State model

NoRav now has three state layers:

1. **NoRav sessions**: encrypted AES-256-GCM state in `NORAV_STATE_DIR/sessions.json`. It stores session metadata, refresh-token hashes, engine IDs, and the legacy Go cookie jar. Session IDs and site names are not used as filenames; opaque HMAC-derived names are used.
2. **Hammerhead browsing sessions**: per-owner session objects in the engine, including destination cookies. They are revoked when the NoRav session is logged out, banned, or disabled. The engine still owns rewriting and destination cookie semantics.
3. **Website profile vault**: encrypted per-session/per-destination-origin snapshots in `NORAV_STATE_DIR/profiles`. A Go-signed meta tag injected into proxied documents gives the page an origin-bound token. The injected profile bridge backs up `localStorage`, `sessionStorage`, visible `document.cookie`, IndexedDB object stores, and Cache Storage entries through exact-origin `postMessage` to the dashboard. The dashboard calls the authenticated `/api/profile` endpoint. Unknown fields and oversized snapshots are rejected. Browser password-manager secrets, HttpOnly destination cookies, and OS-level credential stores are intentionally inaccessible to JavaScript.

On logout/revocation, the Go session, encrypted profile directory, and Hammerhead session are removed. Expired profile directories are pruned on startup.

## Vercel free hobby

Vercel can host the **static dashboard bundle** on the free hobby plan. It cannot host the long-lived Go listeners, the Hammerhead TCP/control listeners, WebSockets, raw sockets, or `io_uring`. Those must run on the self-hosted IPv4 origin.

For Vercel, set build environment variables:

- `VITE_NORAV_API_ORIGIN`: HTTPS origin of the self-hosted Go UI gateway.
- `VITE_NORAV_PROXY_ORIGIN`: HTTPS origin of the self-hosted Go proxy gateway.
- `NORAV_DASHBOARD_ORIGIN` / `NORAV_DASHBOARD_ORIGINS` on Go: exact Vercel dashboard origin(s).
- `NORAV_COOKIE_DOMAIN`: shared registrable parent domain.
- `NORAV_COOKIE_SAMESITE=none`, `NORAV_SECURE_COOKIE=true`, `NORAV_COOKIE_PARTITIONED=true`: required when the dashboard and gateway are cross-site.

If the dashboard is a Vercel domain and the proxy is a raw IPv4 address, browsers cannot share a host-only cookie. Use a shared custom domain with DNS pointing to the self-hosted origin, or keep both origins on the same IPv4 host with two ports. Third-party-cookie blocking can still break cross-site deployments; CHIPS/Partitioned cookies reduce but do not eliminate that platform limitation.

## Protocol support and hard limits

Supported through the browser-facing HTTP(S) proxy:

- HTTP/1.1 and HTTP/2 at the TLS edge (direct Go TLS uses `ServeTLS`, which enables bundled HTTP/2).
- HTTPS destinations with Go outbound HTTP/2 where available, and Hammerhead Node.js HTTP/HTTPS upstream connections.
- WS and WSS upgrades through Nginx, Go's `ReverseProxy`, and Hammerhead; streaming responses, EventSource, range/media responses, fetch/XHR, forms, redirects, and common resource URLs.
- WebTransport/HTTP/3, raw TCP, raw UDP, and arbitrary socket protocols are **not** transparently supported by this architecture. Browsers do not expose raw TCP/UDP to web pages. WebRTC uses ICE/STUN/TURN over UDP/TCP and WebTransport uses QUIC; supporting them requires dedicated relays and browser API interception, not an HTTP rewrite proxy. Vercel Hobby serverless functions cannot provide those long-lived relays either.
- Service workers, WebRTC, certificate pinning, browser extensions, OS password managers, strict origin-bound APIs, and hard-coded absolute origins remain compatibility boundaries. The proxy cannot faithfully impersonate every browser API on every origin.

## Bot detection

"Never detected as a bot" is not a guarantee any honest proxy can provide. Destination sites can use IP reputation, TLS fingerprinting, account behavior, CAPTCHAs, device attestation, and server-side analytics. NoRav does not spoof anti-bot telemetry or claim invisibility. It preserves normal browser headers where lawful, isolates state per user/session, avoids leaking NoRav cookies, and uses real destination TLS. Sites that reject proxy traffic may still reject it.

## Performance choices

- Go uses `io_uring` when available (`NORAV_IO_URING=auto`), with automatic fallback to epoll; `on` requires it.
- The Go gateway uses pooled loopback connections to the engine and control API, no environment proxy, a bounded reverse-proxy buffer pool, immediate flushing for streaming, and a `ReadFrom` fast path in the response tracker.
- Destination DNS and socket connects remain guarded against private, loopback, link-local, metadata, and reserved addresses on both the Go and Node paths.
- HTML profile-token injection is bounded (16 MiB), skips unsupported encodings, and preserves gzip when present.
