# Wi-Fi Drop

Wi-Fi Drop is a small, self-contained Go web server that moves files between a computer and a phone on the **same local Wi-Fi network**. Start it on the computer, point the phone's camera at the QR code in the terminal, and a browser interface opens for uploading files to the computer and downloading files from its shared folder. There is no app to install, no account, no cloud, and no internet connection needed once the binary is built.

> **Security notice:** Wi-Fi Drop speaks plain HTTP and uses a bearer token in a URL. It is designed for trusted local networks only — your home or office Wi-Fi. Do **not** expose it to the internet, port-forward it, or use it on public Wi-Fi. See [Security model and limitations](#security-model-and-limitations).

---

## Contents

- [What it does](#what-it-does)
- [Demo video](#demo-video)
- [Quick start](#quick-start)
- [Requirements](#requirements)
- [Architecture](#architecture)
- [Command-line options](#command-line-options)
- [Accessing it from a phone](#accessing-it-from-a-phone)
- [Authentication and API](#authentication-and-api)
- [Where files are stored and how names work](#where-files-are-stored-and-how-names-work)
- [Configuration reference](#configuration-reference)
- [Security model and limitations](#security-model-and-limitations)
- [Troubleshooting](#troubleshooting)
- [Standalone and cross-platform builds](#standalone-and-cross-platform-builds)
- [Testing](#testing)
- [Verification notes](#verification-notes)

---

## What it does

- **Start and scan** — detects the computer's LAN IPv4 address, starts an HTTP server, prints the URL and access token, and draws a scannable QR code directly in the terminal.
- **Phone → computer uploads** — choose or drag-and-drop several files; each file uploads on its own request with a progress bar, bytes counter, success/failure state, and a readable error message. Existing files are never overwritten; duplicates are saved as `name (1).ext`, `name (2).ext`, and so on.
- **Computer → phone downloads** — browse the shared folder in the browser (name, size, modified time), download individual files, and refresh manually or automatically. Range requests, `HEAD`, and conditional requests are supported through `http.ServeContent`.
- **One small folder** — only top-level regular files in the configured shared directory are visible. Subdirectories, symlinks, hidden files, temporary upload files, and names that are unsafe on any major OS are ignored or rejected.
- **Token authentication** — a fresh 256-bit random token is generated on every start and required for listing, upload, download, and logout. Scanning the QR code (or opening its link) creates a browser session; the token can also be typed in manually.
- **Single executable** — the HTML, CSS, JavaScript, and favicon are embedded with `go:embed`, so the compiled binary needs no asset files at runtime.
- **Responsive vanilla interface** — mobile-first HTML/CSS/JS with light and dark themes, no frontend framework, no build step, no CDN, and no third-party requests. User-controlled file names are always rendered with `textContent`.
- **Graceful shutdown** — `Ctrl+C` or `SIGTERM` stops accepting new connections, lets in-flight requests finish (up to 10 seconds), and exits cleanly.
- **Safe by construction** — streamed uploads (never buffered in memory), temporary file + `fsync` + atomic rename, a mutex around duplicate-name assignment, strict name validation, and defense in depth against path traversal and symlink tricks.

## Demo video

A **7-second silent walkthrough** is included at [`demo/wifi-drop-demo.mp4`](demo/wifi-drop-demo.mp4) (1280×720, H.264, 30 fps, ~0.5 MB). It shows the real app running in a phone-sized viewport against the real server: the lock screen, typing the access token, two uploads with live progress and automatic duplicate renaming, and the updated six-file list on the computer. The recording is a real-time capture of the binary with upload bandwidth throttled so the progress bars are readable.

## Quick start

```bash
cd ~/projects/wifi-drop
go run ./cmd/wifi-drop
```

On the machine used for development Go is not on the default `PATH`; either run the line below first or use the prebuilt `bin/wifi-drop` binary:

```bash
export PATH="$HOME/.local/go/bin:$PATH"
```

What happens on start:

1. Creates the shared directory (`./shared` by default) if it is missing.
2. Generates a new random access token.
3. Detects the computer's LAN IPv4 address (override with `-host`).
4. Binds the HTTP server (default port `8080`; use `-port 0` for any free port).
5. Prints the QR code, phone URL, base URL, token, shared folder, upload limit, and listening address.
6. Keeps running until `Ctrl+C`.

Scan the QR code with the phone's camera and open the link in the phone's browser. If the QR code cannot be scanned, open the printed **Base URL** on the phone and type the **Access token** shown in the terminal. Press `Ctrl+C` in the terminal to stop sharing.

The first build downloads the Go modules listed in `go.sum`; after that, builds and runs are completely offline.

Make shortcuts are available too:

```bash
make run      # go run ./cmd/wifi-drop
make build    # static binary at bin/wifi-drop
make test     # go test ./...
make check    # gofmt check, go vet, go test
```

## Requirements

| Component | Requirement |
|---|---|
| Go toolchain | **Go 1.22 or newer** (`go.mod` declares `go 1.22.0`; developed and tested with Go 1.27.5) |
| Computer OS | Linux, macOS, or Windows (pure Go, no cgo) |
| Phone | Any modern phone browser on the same Wi-Fi; no app install |
| Network | Computer and phone on the same LAN, with client isolation / AP isolation disabled |
| Terminal | A UTF-8 terminal with ANSI colour for the QR code (use `-no-qr` otherwise) |
| Ports | One free TCP port on the computer (default `8080`); allow it through the computer's firewall if prompted |

No database, Redis, Node.js, or other runtime is needed.

## Architecture

```
wifi-drop/
├── cmd/
│   └── wifi-drop/
│       └── main.go                 CLI flags, startup banner/QR, wiring, graceful shutdown
├── internal/
│   ├── auth/
│   │   ├── token.go                crypto/rand token, constant-time validation
│   │   └── token_test.go
│   ├── network/
│   │   ├── network.go              IPv4 interface discovery and ranking
│   │   └── network_test.go
│   ├── qrcode/
│   │   ├── qrcode.go               phone URL builders, half-block terminal QR rendering
│   │   └── qrcode_test.go          includes decoding the rendered QR with an independent reader
│   ├── server/
│   │   ├── server.go               Config, routing, middleware, security headers, logging, recovery
│   │   ├── handlers.go             session, listing, upload, download handlers and JSON helpers
│   │   ├── session.go              in-memory opaque browser session store
│   │   └── server_test.go          HTTP integration tests (in-process and real TCP via httptest)
│   ├── size/
│   │   ├── size.go                 human-readable size parsing and formatting
│   │   └── size_test.go
│   └── storage/
│       ├── storage.go              validation, listing, streaming atomic save, rename-on-collision
│       └── storage_test.go
├── web/
│   ├── embed.go                    //go:embed of the four assets
│   ├── index.html                  lock screen and app shell
│   ├── style.css                   mobile-first responsive light/dark theme
│   ├── app.js                      vanilla JS UI logic (no dependencies)
│   └── favicon.svg
├── demo/
│   └── wifi-drop-demo.mp4          7-second demo video (1280×720, H.264, silent)
├── shared/
│   └── .gitkeep                    default shared directory (contents are ignored by git)
├── bin/                            built binaries (ignored by git)
├── go.mod
├── go.sum
├── Makefile
├── README.md
└── .gitignore
```

### How a request flows

```
phone browser ──HTTP──▶ http.Server (timeouts, MaxHeaderBytes)
                           │
                           ▼
              recoverPanics → securityHeaders → accessLog
                           │
                           ▼
                        http.ServeMux (method + path routing)
                           │
            public routes  │  API routes
         ┌─────────────────┴───────────────────────────┐
         │                                             │
   GET /, static assets                 requireAuth (Bearer header or session cookie)
   GET/POST /api/session                               │
                                        list / upload / download / logout
                                                       │
                                                       ▼
                                            storage.Store (shared folder)
```

### Packages

- **`internal/auth`** — generates 32 random bytes from `crypto/rand` and encodes them as a 43-character URL-safe token (`base64.RawURLEncoding`, 256 bits of entropy). Validation hashes both sides with SHA-256 and compares in constant time with `crypto/subtle`, so neither contents nor partial matches leak through timing.
- **`internal/network`** — enumerates UPnP-style `net.Interfaces()` addresses, keeps only global unicast IPv4 (not loopback, link-local, multicast, or unspecified), and ranks candidates: private LAN ranges score highest, common physical interface names (`eth*`, `en*`, `wlan*`, `wl*`, Wi-Fi/Ethernet descriptions) get a boost, and virtual adapters (Docker, VPN, VM bridges, `utun`, `tun`, `veth`, `vmnet`, etc.) are deprioritized. Remaining detected addresses are printed as hints.
- **`internal/qrcode`** — builds `http://<host>:<port>/?token=<token>` with `net.JoinHostPort` (IPv6-safe), and renders a compact half-block QR code using `github.com/mdp/qrterminal/v3` with explicit black/white ANSI colours, error-correction level L, and a 6-module quiet zone. A stray trailing line produced by the library at even quiet-zone sizes is trimmed.
- **`internal/size`** — parses `-max-upload` values such as `100MB`, `1.5 GB`, `500M`, or a plain byte count; units are binary (1 KB = 1024 bytes). Formats byte counts for banners and error messages.
- **`internal/storage`** — owns the shared directory (absolute, symlink-resolved once at start-up, created with mode `0700`). All filesystem access goes through it. Saves stream to `.wifi-drop-upload-*.part` in the shared directory, `Sync()` the data, then take a mutex, choose a free destination name, and `os.Rename` into place. On any error the temporary file is removed and no partial file is visible.
- **`internal/server`** — pure `net/http` handler built on Go 1.22 method-aware `http.ServeMux` patterns. Middleware order is panic recovery → security headers → access logging → router → auth wrapper on protected handlers. Browser sessions live in a small concurrency-safe in-memory store (`internal/server/session.go`).
- **`web`** — plain HTML/CSS/JS. `app.js` keeps all state in memory, never stores the token (the cookie is `HttpOnly`), and renders user data only via `textContent`/DOM APIs. `embed.go` exposes the assets as an `embed.FS` that the server reads at start-up.
- **`cmd/wifi-drop`** — flag parsing and validation, store/token/listener setup, banner and QR output on stdout (logs go to stderr), signal handling, and graceful shutdown.

### Start-up sequence

1. Parse flags and validate them (`-port`, `-max-upload`, `-dir`, `-host`).
2. `storage.New(-dir)` creates and canonicalizes the shared folder.
3. `auth.Generate()` creates the per-run access token.
4. Pick the bind and advertise address: explicit `-host` (with `0.0.0.0`/`::` replaced by the best detected address in the banner) or the top-ranked detected IPv4.
5. `net.Listen("tcp", ...)` binds first, so the banner can show the real port even with `-port 0`.
6. Build the HTTP handler with the embedded assets, timeouts, logger, and upload limit.
7. Print the banner, QR code, and URLs.
8. Serve until `SIGINT`/`SIGTERM`, then `Shutdown` with a 10-second context; if that expires, `Close` forces open connections shut.

## Command-line options

```
wifi-drop [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-host string` | auto-detected LAN IPv4 | Address to bind to and advertise. Use a specific IPv4 such as `192.168.1.20` to share on one interface. `0.0.0.0` (or `::`) listens on all interfaces but still advertises the best detected LAN IPv4. A host name such as `localhost` is also accepted. |
| `-port int` | `8080` | TCP port. Range 1–65535, or `0` to let the operating system pick a free port (the chosen port is printed in the banner). |
| `-dir string` | `./shared` | Shared directory: files already in it are downloadable, and uploads are saved directly into it. Created if missing. |
| `-max-upload string` | `100MB` | Maximum size per uploaded file. Accepts `B`, `K/KB/KiB`, `M/MB/MiB`, `G/GB/GiB`, `T/TB/TiB` (powers of 1024), plain bytes, and decimals such as `1.5GB`. Must be greater than zero; the upper bound is 1 PiB. |
| `-no-qr` | `false` | Do not draw the QR code in the terminal; the URL, token, and instructions are still printed. |
| `-verbose` | `false` | Log every request, including status polling (`GET` requests are logged at debug level by default). |
| `-h`, `-help` | | Show usage. |

Examples:

```bash
# Default: auto-detect IP, port 8080, ./shared, 100MB limit
go run ./cmd/wifi-drop

# Choose an interface and a different port and folder, raise the limit
go run ./cmd/wifi-drop -host 192.168.1.20 -port 9090 -dir ~/Dropbox/wifi-drop -max-upload 2GB

# Let the OS choose a port; useful for tests or when 8080 is busy
go run ./cmd/wifi-drop -port 0 -no-qr

# Listen on every interface but advertise the best detected LAN address
go run ./cmd/wifi-drop -host 0.0.0.0
```

The banner is written to **stdout**; operational logs go to **stderr** so the QR code stays clean. When multiple interfaces exist, the banner lists the other detected addresses and their interface names so you can spot the right one, for example when a VPN or Docker adapter was ranked below the LAN adapter.

## Accessing it from a phone

1. Start Wi-Fi Drop on the computer.
2. Connect the phone to the **same Wi-Fi network** as the computer (not a guest network with client isolation, and not a mobile hotspot unless the computer is on that hotspot).
3. Scan the terminal QR code with the phone's camera and tap the link.
   - The link opens `http://<computer-ip>:<port>/?token=<token>`.
   - The server validates the token, sets an `HttpOnly`, `SameSite=Strict` session cookie, and redirects (`303`) to `/` so the token does not stay in the address bar or browser history beyond that first request.
   - The app checks `GET /api/session`, sees the session, and shows the upload/download interface.
4. Alternatively, open the printed Base URL and paste the **Access token** into the lock screen. The page has a non-JavaScript fallback that submits the token as `GET /?token=...`, which uses the same redirect-and-cookie flow.
5. If the session is later lost (server restart, 24-hour expiry, or locking), the interface returns to the lock screen and the token must be entered or scanned again.
6. The lock button in the header calls `POST /api/logout`, revokes that browser's session on the server, clears the cookie, and clears rendered file data from the page.

> If a phone cannot reach the computer even on the same Wi-Fi, see [Troubleshooting](#troubleshooting). In particular, many guest networks and some corporate/venue access points block device-to-device traffic.

## Authentication and API

### Token and browser sessions

- Every start generates a new 256-bit token (`32` random bytes, base64url without padding, 43 characters). It is printed in the banner and embedded in the QR URL. Restarting rotates it and invalidates every previous token and session.
- **Bearer credentials:** `Authorization: Bearer <access token>` authenticates a request directly. This is intended for scripts and API clients.
- **Browser session:** scanning the QR link, opening `/?token=...`, or `POST /api/session` with the token mints a random opaque session ID (32 random bytes) stored in memory and sent as the `wifi_drop_session` cookie (`Path=/; HttpOnly; SameSite=Strict`; no `Secure` flag because the server is plain HTTP and no `Max-Age`, so browsers discard it when closed). The cookie never contains the access token itself, so logging out genuinely revokes access for that browser.
- **Precedence:** if an `Authorization` header is present it is evaluated alone and must be a well-formed `Bearer` token; a bad header is not rescued by a valid cookie. Otherwise the session cookie is checked.
- Sessions expire after 24 hours. Up to 256 sessions are kept; the oldest is evicted when a new one is created beyond that. Sessions are in memory only and disappear on restart.
- The token, session IDs, query strings, `Authorization` headers, and cookies are **never written to logs**. Logged events include method, path (without query string), status, response bytes, duration, remote IP, and uploaded file names/sizes.

### Endpoints

| Method & path | Auth | Purpose |
|---|---|---|
| `GET /` | public | Serves the embedded app shell (lock screen). With `?token=<valid>` sets the session cookie and returns `303` to `/`; with an invalid token returns `303` to `/?error=invalid-token` and sets no cookie. |
| `GET /style.css`, `/app.js`, `/favicon.svg` | public | Embedded static assets with explicit content types. They contain no secrets. |
| `GET /api/session` | public | `200 {"authenticated": bool}` for the caller's own credentials. |
| `POST /api/session` | token in body | `Content-Type: application/json`, body `{"token":"..."}`. Success: `204` + session cookie. Errors: `400 invalid_json`, `401 invalid_token`, `413 body_too_large`, `415 unsupported_media_type`. Unknown fields and extra JSON values are rejected. Body limit 4 KB. |
| `POST /api/logout` | required | Requires `Content-Type: application/json`. Revokes the browser session named by the cookie (the access token itself stays valid until restart), clears the cookie, returns `204`. A non-JSON request gets `415` and leaves the session intact. |
| `GET /api/files` | required | `200 {"files":[{"name":"...","size":123,"modified":"2026-01-02T15:04:05.123456789Z"}, ...],"maxUploadBytes":104857600}` — newest first, flat folder only. |
| `POST /api/upload?name=<urlencoded>` | required | Raw request body (`application/octet-stream`) becomes one file. Success: `201 {"file":{...},"renamed":false,"originalName":"..."}` with `Location: /api/files/<escaped name>`. Duplicate names get ` (1)`, ` (2)`, … and `renamed:true`. Errors: `400 missing_name`, `400 invalid_name` (with the specific reason), `413 file_too_large`, `401`, `500`. |
| `GET /api/files/{name}` | required | Streams the file with `Content-Type: application/octet-stream` and `Content-Disposition: attachment; filename=...` (RFC 2231 encoding for non-ASCII names). Supports `HEAD` and `Range` (`206`/`416`). Errors: `400 invalid_name`, `404 not_found`, `401`, `500`. |

All error responses are JSON: `{"error":"machine_code","message":"Human-readable explanation."}`. Protected endpoints answer `401` with `WWW-Authenticate: Bearer realm="wifi-drop"` before any session, listing, storage, or upload work happens. Wrong HTTP methods on known paths return `405` with an `Allow` header; unknown paths return `404`. Traversal-looking download paths are rejected or redirected to a JSON error, never to file bytes.

### API examples with `curl`

```bash
# Suppose the banner printed:
#   Base URL     http://192.168.1.20:8080
#   Access token 1AbC...43-chars...

TOKEN='paste-the-access-token-here'
BASE='http://192.168.1.20:8080'

# Listing (unauthenticated requests get 401)
curl -i "$BASE/api/files"
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/api/files" | jq

# Upload a file
curl -s -X POST -H "Authorization: Bearer $TOKEN" \
     -H 'Content-Type: application/octet-stream' \
     --data-binary @./photo.jpg \
     "$BASE/api/upload?name=photo.jpg" | jq

# Download a file (name must be URL-encoded in the path)
curl -s -H "Authorization: Bearer $TOKEN" \
     -o photo-copy.jpg "$BASE/api/files/photo.jpg"
```

## Where files are stored and how names work

- Uploads land **directly** in the directory given with `-dir` (default `./shared`, relative to the working directory when the server starts). The banner shows the resolved absolute path as **Shared dir**.
- The directory is created with mode `0700` when missing. Nothing is written outside it: every name is validated, checked with `filepath.IsLocal`, and joined to the resolved root, and the final path's parent must equal the root.
- The folder is flat. Only top-level **regular files** are listed or downloadable. Subdirectories, symbolic links, devices, hidden dotfiles, in-progress temporary files (`.wifi-drop-upload-*.part`), and files whose names fail validation are ignored by the listing and cannot be downloaded.
- Files are uploaded one per request by the browser (two requests in flight at a time through a client-side queue). On the server each upload is streamed straight to a temporary file in the shared directory without buffering the file in memory, is `Sync()`ed, and is then renamed into place while holding a mutex. If the upload fails, is too large, or the client disconnects, the temporary file is removed and no partial destination file appears.
- **Existing files are never overwritten.** If `report.txt` exists, the next upload of `report.txt` is stored as `report (1).txt`, then `report (2).txt`, and so on up to 9999 attempts. The original's bytes are untouched. If a numbered variant would exceed the 180-byte name limit, the base name is shortened first (and the extension only as a last resort) so the result still fits and remains a valid name.
- To delete or rename files, use the computer's file manager. The web interface intentionally offers only upload, download, listing, and refresh.

### File name rules

A name is accepted only if **all** of these hold:

- valid UTF-8, between 1 and **180 bytes** (not characters) — leaving room for collision suffixes under common 255-byte filesystem limits;
- not `.` or `..`;
- does not start with a dot (this also keeps temporary/hidden files out of the store);
- does not end with a space or a dot;
- contains no path separators (`/` or `\`);
- contains no control characters (`0x00`–`0x1F`, `0x7F`);
- contains none of `< > : " | ? *`;
- is not a Windows-reserved device name, with or without an extension: `CON`, `PRN`, `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`.

Unicode letters, spaces inside the name, apostrophes, brackets, `&`, `#`, `%`, `;`, `+`, `=`, and leading dots that are not the first character (for example `file..txt`) are allowed. Invalid uploads receive `400` with the exact reason, for example:

```json
{"error":"invalid_name","message":"Invalid file name: names cannot contain path separators."}
```

### Size limit behaviour

- `-max-upload` applies to each uploaded file independently.
- A declared `Content-Length` larger than the limit is rejected with `413` before the body is read.
- Chunked or unknown-length bodies are capped while streaming (`MaxBytesReader` plus a `limit+1` check in `storage.Save`); the excess is never buffered in memory, the temporary file is removed, and the connection is closed.
- A file exactly equal to the limit is accepted; empty (zero-byte) files are accepted.
- `GET /api/files` reports the current limit as `maxUploadBytes`; the browser shows it and rejects oversized files client-side before uploading. The server always enforces it again.

## Configuration reference

| Setting | Where | Default | Notes |
|---|---|---|---|
| Bind/advertise host | `-host` | best detected LAN IPv4 | Auto-detection considers IPv4 only. |
| Port | `-port` | `8080` | `0` = any free port chosen by the OS. |
| Shared folder | `-dir` | `./shared` | Created if missing; resolved to an absolute, symlink-free path at startup. |
| Max upload | `-max-upload` | `100MB` | Per file; binary units; max 1 PiB. |
| QR code | `-no-qr` | shown | Terminal rendering only; does not affect the server. |
| Verbose request logs | `-verbose` | off | GET requests logged at debug level when on. |
| HTTP header timeout | fixed | 10 s | `ReadHeaderTimeout`. |
| HTTP read/write timeout | fixed | 60 s | Normal requests; uploads and downloads extend their own read/write deadlines to 2 hours per transfer. |
| HTTP idle timeout | fixed | 120 s | Keep-alive idle connections. |
| Max request header size | fixed | 64 KB | `MaxHeaderBytes`. |
| JSON body limit | fixed | 4 KB | Session creation requests. |
| Browser session lifetime | fixed | 24 h | In-memory; invalidated on restart or logout. |
| Max concurrent browser sessions | fixed | 256 | Oldest evicted when exceeded. |
| Shutdown grace period | fixed | 10 s | Then open connections are forcibly closed. |
| Upload buffering | fixed | streamed | Uploads are copied in small chunks straight to a temporary file; the file is never held in memory. |

The browser polls `GET /api/files` every 12 s while connected (4 s while offline), refreshes on tab focus/visibility/online changes, and after its own uploads complete. The server sends `Cache-Control: no-store` on every response.

## Security model and limitations

Wi-Fi Drop is designed for a **trusted local network**. Understanding the boundaries matters more than the feature list:

- **Plain HTTP, no TLS.** The token, session cookie, file names, and file contents travel unencrypted over Wi-Fi. Anyone who can observe the LAN traffic or is on the same network may capture them. The lock only stops casual access by someone who does not have the QR code or token; it is not protection against an active attacker on the network. Do not use it on public Wi-Fi, hotel/venue networks, or the open internet, and do not port-forward it.
- **Possession of the token or QR link is full access.** There are no user accounts, roles, or per-file permissions. Anyone who photographs the terminal, sees the URL/token, or is already authenticated can list, download, upload until the disk or limit is reached, and keep using the token until the server restarts.
- **Token in URL on first contact.** The token appears in the QR code, the banner, and the first `GET /?token=...` request. The server immediately redirects to `/` and sets a cookie, so normal browser history beyond the redirect does not retain it, but proxies/access logs outside the app (for example a reverse proxy you add yourself) could. Wi-Fi Drop's own logs never include query strings.
- **Cookie attributes.** `HttpOnly` protects the session ID from page scripts; `SameSite=Strict` blunts cross-site request forgery; `Secure` is intentionally absent because HTTP would prevent the cookie from working. Cookie and token are visible to a network eavesdropper, as above. State-changing API calls `POST /api/session` and `POST /api/logout` require `Content-Type: application/json`; `SameSite=Strict` keeps the session cookie from riding along on cross-site requests. The server does not validate the `Host` header or implement extra anti-DNS-rebinding measures; the token remains required for API access.
- **No encryption at rest, no virus scanning, no content filtering.** Uploaded files are ordinary files in the shared folder. Downloading an executable or document is the user's responsibility, just as with email attachments.
- **Single shared folder, no quotas.** Every file is visible to every authenticated client. The total size of the folder is limited only by available disk space; `-max-upload` limits individual files only. There is no automatic cleanup, versioning, or recycle bin. Use `-dir` to keep Wi-Fi Drop pointed at a dedicated folder, never at your home directory.
- **No delete, rename, or move over HTTP.** Those operations happen only through the computer's file manager. There is no resume/pause for uploads; a failed upload must be retried from the beginning. The browser queues two uploads at a time.
- **Flat folder only.** Uploading `subdir/file.txt` or downloading nested paths is rejected. Existing subdirectories, hidden files, and symlinks are ignored rather than served.
- **Symlink and filesystem edge cases.** Listing uses directory entries' own info (not targets) and downloads `Lstat` the file and reject anything that is not a regular file. The shared directory is created `0700` to reduce tampering by other local users. As with any user-space file server, a local process/attacker with write access to the shared folder could race a checked path; do not run it in a folder that untrusted local users can modify.
- **Memory and sessions.** Browser sessions are kept in memory (no persistence across restarts) and capped at 256 entries with oldest-first eviction; creating more than 256 sessions can log out the oldest browser. The token itself never expires while the process runs.
- **Logs and privacy.** The server logs request method, path (no query string), status, bytes, duration, remote IP, and upload name/size/rename status. Tokens, cookies, and `Authorization` headers are never logged, but file names and client IPs are.
- **Terminal QR output** assumes ANSI colours and UTF-8. It may not render well in a very narrow terminal, a non-colour log viewer, or an IDE run console; use `-no-qr` and the printed URL/token in that case.
- **Allow-list of platforms.** Path and device-name validation follows Windows portability rules even on Linux/macOS, so a name rejected here might be legal on POSIX. This keeps folders portable and predictable.

## Troubleshooting

### The phone cannot open the URL / times out

- Confirm the phone is on the **same** Wi-Fi network (same SSID/VLAN), not on mobile data and not on a guest network. Guest Wi-Fi and many public/venue access points enable **client isolation / AP isolation**, which blocks phone-to-computer traffic; disable it on your router or use a different network.
- Make sure the server is still running. If the terminal shows `Shutting down` or the process exited, restart it and rescan: the token and URL change every start.
- Check the computer's firewall. On first start Windows Defender, macOS, and some Linux desktops may prompt to allow incoming connections; allow the app for private/local networks. For `ufw`, for example: `sudo ufw allow 8080/tcp` (restrict it to your LAN subnet where possible). On Linux with `firewalld`, open the port or add the service; for this session only, allow the TCP port from your local subnet.
- Disable any VPN on the computer or phone temporarily, or pass `-host <LAN IP>` so Wi-Fi Drop binds only to the physical LAN adapter.
- Test from the computer itself first: `curl http://127.0.0.1:8080/` and `curl -H "Authorization: Bearer <token>" http://127.0.0.1:8080/api/files`. If that works locally but not remotely, the issue is network/firewall related.
- Some routers use a separate guest SSID or a `192.168.0.x` vs `192.168.1.x` subnet mismatch. Verify that the computer's address printed in the banner is in the same subnet as the phone's Wi-Fi address.

### Wrong network interface chosen, or Docker/VPN addresses listed

Wi-Fi Drop ranks private LAN addresses with physical-interface names highest and virtual/VPN/Docker adapters lower, but ranking is heuristic. The banner lists other detected addresses and their interface names; pass the right one explicitly:

```bash
./bin/wifi-drop -host 192.168.1.20    # replace with the LAN address from the list
```

If no usable address is detected, run `ip -4 addr` (Linux), `ipconfig getifaddr en0` (macOS), or `ipconfig` (Windows) and pass the result with `-host`.

### Port 8080 is already in use

Use another port (`-port 9090`) or let the OS choose one (`-port 0`, the chosen port is printed in the banner). Ensure the phone uses the new URL/QR code.

### The terminal QR code does not scan

- Maximise the terminal, or zoom out until the whole QR code with its white border is visible, and scan from a normal viewing distance.
- Use `-no-qr` and open the printed Base URL on the phone, then type the Access token.
- If your terminal does not support true-colour/256-colour backgrounds the half-block characters may invert; using a standard terminal (GNOME Terminal, iTerm2, Windows Terminal, Linux virtual console) or running `wifi-drop -no-qr` avoids the problem.

### The session ended / "That access token is not valid"

- Tokens are regenerated on every start and browser sessions live in memory. After any restart, old QR links and cookies stop working: scan the new QR code or enter the new token from the terminal.
- A browser session also expires 24 hours after login; log in again.
- Wrong tokens are rejected with a short inline message on the lock screen. Check for accidental spaces or line breaks when pasting the 43-character token.

### Upload fails or returns 413

- `413 file_too_large` means the file exceeds `-max-upload` (default 100 MB). Restart with a larger value such as `-max-upload 2GB`. The browser also blocks obviously oversized files before sending them.
- `400 invalid_name` includes the reason (for example, a colon or `?` in the name, a leading dot, or a name over 180 bytes). Rename the file on the phone/computer first.
- If the browser shows a network error, the computer may have stopped, the phone left Wi-Fi, or the file exceeded a proxy/network limit. Large uploads have a two-hour per-transfer server deadline; keep the screen awake while uploading.
- Files that already exist are saved with ` (1)`, ` (2)`, …; check the upload card and the file list for the final name rather than expecting the original to be replaced.

### A file in the shared folder is not listed or cannot be downloaded

The folder is flat and filtered. Check that the item is a **top-level regular file**, its name does not start with `.`, does not contain characters such as `< > : " | ? *`, does not contain path separators, is at most 180 bytes long, and is not a Windows-reserved name. Directories, symlinks, device files, and temporary `.wifi-drop-upload-*.part` files are intentionally hidden. Press the Refresh button or wait for the next poll. Files created directly on the computer also appear after a refresh.

### The browser shows "Connected" or "Offline" oddly

The status pill reflects the browser's own requests: `Connected` when `GET /api/files` succeeds, `Offline` when it fails, with automatic retries every 4 seconds while offline. If the phone sleeps or the Wi-Fi drops, the next poll or focus event refreshes the state. A permanently offline indicator while the phone can reach other sites usually points to the computer's Wi-Fi/firewall or the phone being on a different network.

### Logs are too noisy or too quiet

Request logs go to stderr. Only non-GET requests and errors are logged by default; pass `-verbose` to include every GET/status poll. The banner and shutdown notices go to stdout.

## Standalone and cross-platform builds

Wi-Fi Drop is pure Go (no cgo). Build a static single-file executable with `go build`:

```bash
# Native build for the current machine
CGO_ENABLED=0 go build -trimpath -o bin/wifi-drop ./cmd/wifi-drop

# Linux
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -o dist/wifi-drop-linux-amd64    ./cmd/wifi-drop
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -o dist/wifi-drop-linux-arm64    ./cmd/wifi-drop

# Windows
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o dist/wifi-drop-windows-amd64.exe ./cmd/wifi-drop
CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -trimpath -o dist/wifi-drop-windows-arm64.exe ./cmd/wifi-drop

# macOS
CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -trimpath -o dist/wifi-drop-darwin-amd64   ./cmd/wifi-drop
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -o dist/wifi-drop-darwin-arm64   ./cmd/wifi-drop
```

- Each output is a single executable containing the web interface; copy it to the target machine and run it directly. No Go toolchain or asset files are needed on the target.
- The build commands above were compile-checked for `linux/amd64`, `linux/arm64` (host), `windows/amd64`, `windows/arm64`, `darwin/amd64`, and `darwin/arm64`. Runtime verification was performed on Linux only; see [Verification notes](#verification-notes).
- On Windows, run `wifi-drop-windows-amd64.exe` from PowerShell or Windows Terminal; allow it through Windows Defender Firewall for **Private** networks when prompted. On macOS, allow incoming connections if the application firewall prompts. Path separators, reserved device names, and the shared-folder layout are handled portably.
- `-dir` defaults to `./shared` relative to the current working directory of the shell that launches the binary, so start it from a folder where you want the shared directory to live, or pass an absolute `-dir`.

## Testing

The repository contains Go unit and HTTP integration tests (49 top-level test functions and many subtests). Run everything from the project root:

```bash
export PATH="$HOME/.local/go/bin:$PATH"   # only needed on this machine
gofmt -l .                                # must print nothing
go vet ./...
go test ./...
go test -race ./...
go test ./... -cover
node --check web/app.js                   # optional: JS syntax check (Node.js)
```

Coverage by package (last run):

| Package | Coverage | What is covered |
|---|---|---|
| `internal/auth` | 100.0% | token length/entropy/charset, uniqueness, constant-time validation edge cases, nil/empty handling, random-source failure, `New` |
| `internal/size` | 93.2% | parsing units/decimals/plain bytes/commas/errors, formatting |
| `internal/network` | 94.4% | IPv4 filtering, virtual vs physical scoring, ordering, empty results |
| `internal/qrcode` | 91.7% | URL building incl. IPv6, escaping, bad input, and **decoding the terminal half-block output with an independent QR reader** (`gozxing`) to assert it contains the exact phone URL |
| `internal/storage` | 81.5% | name validation table, listing order and filtering, symlink/dir/temp exclusion, streaming saves, size limits, zero-byte and large files, duplicate naming and long-name trimming, concurrent same-name saves, cancellation cleanup |
| `internal/server` | 86.1% | unauthenticated rejection on every protected endpoint, bearer/cookie precedence, malformed credentials, session lifecycle and QR-link login, logout revocation, invalid tokens, index/assets/404/405, security headers, upload/list/download round trip (Content-Length, Content-Disposition, HEAD, Range 206/416, empty and Unicode files), duplicate rename responses, invalid-name reasons, traversal and shared-folder isolation (incl. symlink and forged hidden files), declared and chunked oversize uploads with no temp leftovers, concurrent uploads/listings/downloads, panic recovery, config validation, and log redaction of tokens, session IDs, and query strings |

Additional verification performed against the compiled binary (not committed as test code):

- Started `bin/wifi-drop` on a real TCP port via auto-detected LAN IP and exercised it with `curl`: 401 without credentials, QR link `303` + session cookie, cookie and bearer access, upload/list/download, duplicate rename, invalid names, traversal, symlinks, declared and chunked oversized uploads (`413`), malformed session requests, logout revocation, absence of token/cookie/query strings in stderr logs, and clean exit (`0`) on `SIGINT`.
- Drove the browser UI in headless Chromium against the running binary: lock screen, wrong and correct token, session cookie attributes, multi-file upload with client-side oversize rejection, duplicate rename message, manual refresh, download, XSS-safe rendering of special-character names, mobile layout overflow check, lock/logout clearing the DOM and revoking the session, QR-link auto-login with URL cleanup, and invalid-token error handling — with no uncaught page errors or unexpected console errors.
- Cross-compilation for all targets listed above.

## Verification notes

- **Real phone hardware was not used.** The phone-side flow was verified with HTTP clients, an independent QR *decoder* reading the terminal-rendered QR code, and a headless Chromium browser at a phone-sized viewport. Actual scanning with a physical phone camera, mobile Safari/Chrome quirks, and real router/firewall configurations remain unverified in this environment.
- Runtime testing was on **Linux arm64**. Windows, macOS, and other Linux architectures were compile-checked only.
- The QR pipeline was verified in two layers: unit tests render the terminal QR and decode it with `gozxing` to the exact URL, and the real binary was started to confirm the QR block and matching phone URL are printed in the banner.
- The project was built with Go 1.27.5; `go.mod` sets the language version to Go 1.22.0, which is the minimum toolchain expected to build it. Older Go versions are not supported because the server uses Go 1.22 method-aware `ServeMux` patterns and range-over-int loops.
