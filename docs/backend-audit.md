# NoRav backend audit and deployment plan

This audit covers the proxy path (`/api/proxy/session`, the public gateway,
and the Hammerhead sidecar), not only the dashboard UI. It intentionally
separates facts that can be fixed in this repository from requirements that
need infrastructure which Vercel Hobby cannot provide.

## Executive decision

Keep **Go** for the public gateway, authentication, policy, observability, and
TLS. Keep the **Node/Hammerhead sidecar** for browser-oriented rewriting.
A full Rust rewrite is not currently justified: Rust would replace the Go
gateway, but it would not remove Hammerhead, and there is no equivalent
mature browser rewriting engine already present in this project.

The current two-process design is appropriate for a persistent Linux VM, not
for a Vercel Hobby function. Vercel can host the static dashboard and a small
control API, but it cannot host this proxy as written:

- Hammerhead needs two long-lived listeners and a control listener.
- Proxy sessions and destination cookies are stateful.
- WebSockets and long-lived responses need connection affinity.
- Vercel Hobby functions have an ephemeral filesystem and no persistent
  process, inbound socket, or guaranteed stable outbound IP.
- The Go service opens Linux listeners and optionally uses `io_uring`; those
  are incompatible with the function execution model.

Therefore there are two viable deployments:

1. **Persistent VPS (recommended):** Go + Node sidecar + Nginx/Caddy. This is
   the only option in the current design that can provide a direct public IPv4
   address and durable session state.
2. **Hybrid Vercel deployment:** Vercel hosts the dashboard/control API, but a
   persistent external worker hosts Hammerhead. Session metadata must move to
   an external database/KV and the Vercel control API must authenticate to the
   worker. The current host-only `norav_sid` cookie cannot cross from a
   `*.vercel.app` dashboard to a worker on another hostname, so this also
   needs a deliberate, short-lived worker-session authentication design (or
   one hostname routed to both services). This is materially more complex and
   Vercel is then only a UI/API host, not the proxy host.

## Correct proxy-opening flow

The working flow is:

1. The dashboard calls `POST /api/proxy/session` on the dashboard origin.
2. Go validates the target and calls the loopback-only engine control API.
3. The engine creates/reuses a Hammerhead session keyed by the NoRav session
   ID and returns a URL below the public **proxy** origin.
4. The dashboard loads that URL in a sandboxed iframe on a different port
   (therefore a different browser origin).
5. Hammerhead rewrites the destination document and its resources. The Go
   gateway strips only NoRav's own cookies before forwarding to the engine;
   Hammerhead owns destination cookies.

The dashboard and proxy must remain on the same hostname but different ports
if the dashboard is to use the host-only session cookie at the proxy origin.
A direct IPv4 deployment must use that IPv4 address for **both** origins. If
the dashboard remains on a DNS hostname and the proxy moves to an IPv4
literal, the browser will not send the host-only dashboard cookie to the
proxy.

### Navigation defect fixed in this change

Hammerhead posted `norav:navigation` with `window.parent.postMessage`, but the
React dashboard only listened for a synthetic `window` event. Consequently the
address bar and history did not reliably follow in-frame navigation. The
dashboard now:

- accepts messages only from the active iframe window,
- requires the exact proxy origin of the current frame URL,
- validates that the payload is a `norav:navigation` HTTP(S) URL, and
- forwards it to the existing history/address update path.

This also avoids accepting navigation messages from arbitrary third-party
frames.

## Persistence model

The implemented durable state is deliberately split:

| State | Owner | Persistence | Security boundary |
|---|---|---|---|
| NoRav session, role, expiry, refresh hash, device/IP metadata | Go | `data/sessions.enc` | AES-256-GCM, atomic `0600` replacement |
| Destination cookie jar | Hammerhead | `data/engine-sessions.enc` | AES-256-GCM, atomic `0600` replacement |
| Stable Hammerhead session ID | Hammerhead | Same encrypted engine file | Restores the cookie jar and browser storage namespace |
| `localStorage` | Browser | Browser-managed Hammerhead storage | Namespaced by stable engine session ID and destination host |
| `sessionStorage` | Browser | Browser tab/session | Not suitable as durable server storage |
| IndexedDB, Cache Storage, OPFS, service workers | Browser | Not durably synchronized by this project | Incompatible with a full cross-device guarantee |

A stable engine ID is important: Hammerhead's browser storage key includes
that ID. Preserving it lets a returning browser find its existing site
storage after a sidecar restart. Server-side cookie persistence does **not**
replace browser storage and vice versa.

Passwords are not stored by NoRav. Website passwords are entered into the
destination page and handled by the destination site; storing them would
create a high-value credential vault. NoRav must not inject or persist those
passwords itself.

For horizontal/serverless deployment, replace the two encrypted files with
an external transactional store (for example Postgres/Redis for session
metadata and encrypted blobs in object storage). Never use a Vercel function's
local filesystem for this state.

## Issue inventory

### Critical / architectural

1. **Vercel incompatibility.** The current binary starts two listeners and
   expects a separately running sidecar. It cannot be deployed as one Vercel
   Hobby function. `io_uring` is also Linux-specific and unnecessary there.
2. **Direct IPv4 is not provided by Vercel.** A Vercel deployment exposes
   HTTPS domain names, not a raw public IPv4 listener. Direct IPv4 requires a
   VPS/provider with a public IPv4 address and an edge proxy (Nginx/Caddy).
3. **Two mutable state stores are process-local.** Before this change, Go
   sessions, Hammerhead cookies, and Hammerhead browser-session IDs were lost
   on restart. Restart-safe encrypted snapshots are now implemented.
4. **No session cleanup.** Expired Go sessions were only removed when their
   ID was looked up. A periodic cleanup was added.
5. **Logout/admin revocation did not close the engine session.** The old Go
   session disappeared but destination cookies remained in Hammerhead until
   engine expiry. Logout, friend-access disablement, and admin revocation now
   call the engine's authenticated revocation endpoint.
6. **Old proxy implementation is dead code.** `server/proxy.go`,
   `server/rewrite.go`, `server/js_rewrite.go`, `server/bridge.js`, and
   `server/websocket.go` contain a second URL-rewriting proxy, but the public
   gateway routes to Hammerhead and does not register those handlers. README
   capability claims should distinguish Hammerhead behavior from this unused
   implementation. Removing it will reduce maintenance ambiguity.
7. **The public origin is security-critical.** `NORAV_PUBLIC_ORIGIN` and the
   externally visible proxy origin must match exactly. A mismatch produces
   broken URLs or unsafe host validation. The Go and engine configurations
   are separate and can drift.

### Authentication and session security

8. **A single global access key controls all owner access.** It is suitable
   for a private single-user deployment, not multi-tenant hosting.
9. **Four-to-twelve digit friend PINs are weak.** IP throttling helps but does
   not stop a distributed guessing attack. Use a longer PIN/passkey or an
   identity provider for internet-facing deployments.
10. **`sameOrigin` accepts a missing `Origin` header.** Browser form posts can
    omit it. State-changing endpoints should require an exact Origin (or a
    correctly validated CSRF token) when browser requests are expected.
11. **The auth-cookie signature is not bound to a session ID.** It proves
    knowledge of the signing key and expiry, not ownership of the particular
    `norav_sid`. Binding the signed value to the session would prevent a
    copied auth cookie from being paired with another session.
12. **Changing the access key invalidates all encrypted persisted state.**
    The cookie-signing and state-encryption keys are derived from it. Use a
    separate, rotatable state-encryption secret for production.
13. **Session IDs are bearer credentials.** They are encrypted at rest now,
    but must never be put in URLs, logs, analytics, or error messages.
13a. **A Vercel dashboard and a proxy worker on different hostnames cannot
    share the current host-only session cookie.** A hybrid deployment needs a
    separate worker-token exchange; copying the dashboard SID into a URL would
    leak it through history, referrers, and logs.

### Proxy correctness and site compatibility

14. **A reverse proxy is not a real browser.** Client hints, TLS fingerprints,
    WebRTC, some authentication flows, certificate pinning, service workers,
    and strict origin-bound APIs can fail. Hammerhead improves compatibility
    but cannot promise every site.
15. **Bot detection cannot be guaranteed away.** Destinations can inspect the
    proxy IP reputation, TLS/HTTP fingerprint, header consistency, cookies,
    JavaScript capabilities, and behavior. No implementation can honestly
    promise that a proxied request is "never detected". The safe objective is
    correct browser semantics and compatibility, not bypassing CAPTCHAs,
    account controls, or explicit anti-abuse systems.
16. **Shared proxy origin changes web semantics.** The iframe is deliberately
    a different origin, which protects the dashboard but breaks sites that
    assume their exact origin. Service workers are not supported.
17. **The old bridge disables service workers and rewrites only common URL
    paths.** It is not wired into the Hammerhead route and must not be used as
    evidence that arbitrary JavaScript-generated URLs work.
18. **WebSocket handling in the old Go path is not registered.** Hammerhead
    normally proxies WebSockets itself, but the dead `/socket` implementation
    and its tests can mislead maintainers.
19. **The old WebSocket upgrader has `CheckOrigin: nil`.** If that path is
    re-enabled, it must enforce the allowed proxy/dashboard origin explicitly.
20. **CSP `frame-ancestors` is stripped from destination responses.** This is
    necessary to embed sites but weakens destination CSP. Only proxy response
    headers should be changed, and the exception should be documented.
21. **Large streamed responses are intentionally not buffered.** Do not add a
    blanket response-size limit; it breaks audio/video and downloads. Apply
    limits to parsed/rewritten bodies only, as the existing code does.
22. **The integration test depends on `example.com`.** It failed in the
    sandbox when DNS/upstream access was unavailable. Add a local deterministic
    upstream fixture so core proxy behavior does not depend on the Internet.

### Network and SSRF protection

23. **Literal private IPs and special ranges are blocked.** The Go dialer
    resolves DNS itself and rejects non-public answers, preventing the usual
    DNS-rebinding gap between validation and connection.
24. **The Node engine uses a global `dns.lookup`/socket monkey patch.** This
    is effective but broad: it can affect unrelated sidecar traffic and is
    sensitive to Hammerhead internals. Keep it, but regression-test DNS
    rebinding, redirects, and WebSockets after upgrades.
25. **Only ports 80, 443, 8080, and 8443 are allowed.** This is a useful
    containment policy but prevents legitimate sites on other ports.
26. **Forwarded headers are trusted from loopback peers.** This is valid only
    when the gateway is bound to loopback and the only writer is the local
    reverse proxy. Direct public binding plus untrusted local processes would
    break that assumption.
27. **Destination URLs and query strings can contain secrets.** Structured
    logs and analytics must avoid storing full query strings for login,
    password-reset, OAuth callback, and token-bearing URLs.

### Direct IPv4 and TLS

28. **TLS certificates need an IP Subject Alternative Name.** A normal domain
    certificate is not valid for `https://203.0.113.10`. Use a trusted
    certificate for the literal IP or terminate TLS at an edge that has one.
29. **Use IPv4 literals in both dashboard and proxy origins.** Cookies are
    host-only and ports do not change cookie host scope, so sharing the IPv4
    literal keeps authentication working.
30. **Do not expose plain HTTP login traffic over an untrusted network.** The
    README already warns about this; it should remain a deployment blocker.
31. **Check WebRTC and local-network requests.** A browser inside the proxy
    iframe can still make some local-network requests unless the page/adapter
    constrains them. Treat browser-side network isolation as a separate work
    item.

## Recommended work order

1. Keep the persistent-VPS topology and use it for the requested direct IPv4
   deployment. Put the engine and Go gateway behind one Nginx/Caddy edge.
2. Wire engine revocation into Go logout, admin revocation, PIN disablement,
   and expiry cleanup.
3. Replace the access-key-derived state key with an independent secret and
   add session/audit IDs to signed cookies.
4. Remove or clearly quarantine the dead second proxy implementation.
5. Require exact Origin on state-changing endpoints and add CSRF tests.
6. Add deterministic local-upstream integration tests and restart tests for
   both encrypted stores.
7. If Vercel is mandatory, implement only the dashboard/control API there,
   move state to an external KV/object store, and keep Hammerhead on a
   persistent worker.
8. Do not market the proxy as undetectable. Test compatibility and document
   known failures instead.
