# Selenoid – Working Notes

> Keep this file updated with new findings while working on the repo.

## What is it?
- Fork of `aerokube/selenoid` (upstream is **unmaintained**), maintained as `telekom-mms/selenoid`.
- Go implementation of a Selenium hub: starts one browser **Docker container** (or local driver process) per session and proxies WebDriver requests to it.
- Selenoid itself runs in a container and controls Docker via the mounted `/var/run/docker.sock` (Docker-out-of-Docker, sibling containers).
- Go module name is still `github.com/aerokube/selenoid` (do not rename imports!).

## Tech / Build
- Go `1.26.11` (`go.mod` directive; workflows use `go-version: ~1.26.11`), Docker SDK `github.com/docker/docker v28`.
- Go is not on PATH, but an SDK exists at `C:\Users\A342540\sdk\go1.27.4\bin` (set `GOTOOLCHAIN=local`). Docker Desktop is available.
- On Windows, `TestConfigError` and `TestS3Uploader` fail (OS-specific error messages/paths) – pre-existing, not a regression.
- Reliable test run (like CI, incl. `-race`): `docker run --rm -v "${PWD}:/src" -w /src golang:1.26 go test -tags 's3 metadata' -race -count=1 ./...`
- Tests share global state (`manager`, `queue`, `sessions`, `timeout`). Tests that change `timeout` must restore it (`t.Cleanup`): a leaked 30ms `timeout` made `TestFileUploadTwoFiles` hang (session timer released the queue, then the test's `queue.Release()` blocked forever). Fixed.
- `-count>1` fails in `TestGetKey` (pre-existing, global state); use `-count=1`.
- govulncheck locally: `docker run ... golang:1.26 bash -c 'go install golang.org/x/vuln/cmd/govulncheck@latest && $(go env GOPATH)/bin/govulncheck -tags "s3 metadata" ./...'`. After the 2026 dependency bump: 0 reachable vulns (only unreachable, unfixed ones in docker/docker v28 and aws-sdk-go v1).
- `ci/test.sh`: `go test -tags 's3 metadata' -race ... ./...` + `govulncheck` (exclusions in `.govuln_exclude`). Before 2026-12 it lacked `./...` and only tested the root package.
- `ci/build.sh`: cross-compile with `gox` → `dist/selenoid_<os>_<arch>`; ldflags set `main.gitRevision`, `main.buildStamp`.
  - Caution: `{{.Dir}}` in the output name = checkout directory name (`selenoid` in CI); Dockerfile expects `dist/selenoid_linux_$TARGETARCH`.
- Build tags: `s3` (S3 upload, `upload/s3.go`), `metadata` (`metadata.go`, session metadata JSON). Without tags these features are missing.
- `Dockerfile`: alpine:3, only copies the prebuilt binary; entrypoint `-listen :4444 -conf /etc/selenoid/browsers.json -video-output-dir /opt/selenoid/video/`.

## CI/CD (`.github/workflows`)
- `test.yml`: on PR → test + build + codecov.
- `build.yml`: push to `master` → test, build, image `ghcr.io/telekom-mms/selenoid:latest`.
- `release.yml`: on release → additionally uploads assets + tag `ghcr.io/telekom-mms/selenoid:<version>`.
- Image build has no `platforms:` → runner architecture only (amd64).
- Docs publishing (`ci/docs.sh`) is commented out.

## Code Structure
| Path | Content |
|---|---|
| `main.go` | Flags (`init()`), Docker client creation (API version negotiation, `DOCKER_API_VERSION` overrides), HTTP routing (`handler()`), graceful shutdown |
| `selenoid.go` | Handlers: `create` (new session), `proxy`, `reverseProxy` (download/clipboard/devtools), `vnc`, `logs`, `video`, `fileUpload`, session timeouts |
| `service/` | `Manager.Find` picks starter: `image` as string → `Docker`, as array → `Driver` (local process). `docker.go` = container create/start/ports/video container |
| `session/` | `Caps` (incl. `selenoid:options`), `Session`, thread-safe `Map` |
| `config/` | Loads `browsers.json` (reload via `SIGHUP`), `Find(name, version)`, `/status` state |
| `protect/queue.go` | Limit (`-limit`) + wait queue; header `X-Selenoid-No-Wait` |
| `event/` | Listeners: FileCreated / SessionStopped (used by `upload/`, `metadata.go`) |
| `upload/` | Uploader interface, S3 implementation (build tag `s3`) |
| `jsonerror/`, `info/` | W3C error format, user/remote from request |
| `docs/*.adoc` | Original docs (flags, capabilities, Docker Compose, video, logs …) |

## Key Endpoints
`/wd/hub/session` (POST create), `/wd/hub/session/{id}/...` (proxy), `/status`, `/ping`, `/vnc/{id}` (WS), `/logs/{id}` (WS or files), `/video/`, `/download/{id}/`, `/clipboard/{id}`, `/devtools/{id}/`, `/file` (only with `-enable-file-upload`).

## New Session Flow (`create`)
1. Queue middlewares (`Try` → `Check` → `Protect`).
2. Parse caps (JSON Wire `desiredCapabilities` or W3C `alwaysMatch` + `firstMatch`, merged via mergo).
3. `manager.Find` → `StartWithCancel()` (start container, wait for port, optional video container).
4. Forward session request to browser container (retry `-retry-count`, timeout `-session-attempt-timeout`; on 404 falls back to `/wd/hub`).
5. Store session in `sessions`, idle timeout (`-timeout`, cap `sessionTimeout` ≤ `-max-timeout`).
6. On end: remove container, rename video/log, fire events.

## Networking Logic (common source of errors!)
- `inDocker` = existence of `/.dockerenv`.
- `DOCKER_HOST` set (with host IP) → ports bound on host, access via `<IP>:<HostPort>`.
- In Docker without IP → direct access to **container IP** in network `-container-network` (default `default` = bridge). Selenoid and browsers must share the network.
- Outside Docker → `127.0.0.1:<HostPort>`.
- Browser container ports: Selenium (from config, usually 4444), VNC 5900, Devtools 7070, Fileserver 8080, Clipboard 9090.
- Video: bind mount is resolved on the **host** → set `OVERRIDE_VIDEO_OUTPUT_DIR` to the host path when Selenoid runs in a container.
- Containers run `privileged` by default (disable with `-disable-privileged` → then `CAP_ADD SYS_ADMIN`), `AutoRemove: true`.

## Container Cleanup Path (investigated: leftover containers on Docker 29.5.1)
- `driver.quit()` → `DELETE /wd/hub/session/{id}` → `proxy()` (`selenoid.go` ~532): under `sess.Lock` it sets `cancel = sess.Cancel`, removes session, `queue.Release()`. Cancel runs **after** the proxied DELETE finishes, in a separate goroutine (`done` channel).
- `Cancel` (`service/docker.go`): stop video container → copy logs (optional, bounded by cleanup timeout) → deferred `removeContainer`.
- Cleanup timeout = `-session-delete-timeout` (`Environment.SessionDeleteTimeout`, fallback 30s) via `cleanupTimeout()`; cleanup Docker calls use their own `context.WithTimeout`, never the unbounded create `ctx`.
- `removeContainer(cli, requestId, id, timeout)`: force-remove with retry every 500ms until success/NotFound or timeout. Needed because containers use `AutoRemove: true` → daemon auto-remove races with our remove (409 Conflict "removal ... already in progress"); retry also covers a failed auto-remove. Errors checked with `cerrdefs` (`github.com/containerd/errdefs`).
- `stopVideoContainer`: TERM + wait (so the video gets finalized), then **always** removes, even if kill fails.
- `StartWithCancel`: all error paths after container start remove the browser container (incl. `NetworkConnect` for additionalNetworks).
- Unit tests for this: `service/docker_test.go` (mock Docker API via `httptest`, `client.WithVersion("1.44")`).
- Still open: `reverseProxy()` (devtools/download/clipboard) mutates `sess.TimeoutCh` **without `sess.Lock`** → data race with `proxy()`; possible double `close` panic or orphaned timers.
- Still open: on shutdown, async cancel goroutines may not finish before process exit.
- Useful log markers: `SESSION_DELETED`, `REMOVING_CONTAINER`, `RETRYING_CONTAINER_REMOVAL`, `CONTAINER_REMOVED`, `FAILED_TO_REMOVE_CONTAINER`, `FAILED_TO_STOP_VIDEO_CONTAINER`, `VIDEO_CONTAINER_STOP_TIMED_OUT`.

## Tests
- `selenoid_test.go`, `service_test.go`, `config_test.go`, `utils_test.go`, `s3_test.go` (tag `s3`), `service/docker_test.go`.
- Docker API is mocked via `httptest` (`service_test.go` points `DOCKER_HOST` to the mock server) – no real Docker required.

## Recent Changes in the Fork
- Docker API version negotiation instead of a fixed old version (fixes "client version too old").
- Go upgrade, release/build workflows switched to GHCR.
- Dependency bump (minor/patch only): Go 1.25 → 1.26.11, x/net 0.63, otel 1.48, go-connections 0.8.2, gorilla/websocket 1.5.3, mafredri/cdp 0.35, testify 1.12.1, plus indirect deps. Fixed 13 reachable vulns (stdlib, x/net, otel).
- Deliberately NOT upgraded (migrations, not bumps) – see TODO below.

## TODO (open work)
- [ ] **Migrate `github.com/docker/docker` v28 → `github.com/moby/moby/client` (+ `moby/moby/api`)**
  - v28.5.2 is the last release of the old module path; Docker 29 split the SDK into new modules.
  - Affects `main.go` (client creation/negotiation), `service/docker.go` (container/network/image types, `nat`), `service_test.go` and `service/docker_test.go` (mock API version).
  - govulncheck reports unfixed (currently unreachable) vulns in docker/docker v28 (GO-2026-5746, -5668, -5617, -4887, -4883); the last two are in `.govuln_exclude`.
  - Verify against Docker 29.x (container cleanup path, API version negotiation).
- [ ] **Migrate `github.com/aws/aws-sdk-go` v1 (EOL) → `github.com/aws/aws-sdk-go-v2`**
  - Only used in `upload/s3.go` and `s3_test.go` (build tag `s3`).
  - New API: config loading, S3 client, upload manager (`feature/s3/manager`); keep existing flags (endpoint, region, path style, SSE, storage class, include/exclude).
  - Unfixed (unreachable) vulns in v1: GO-2022-0646, GO-2022-0635.
- [ ] **Migrate `github.com/imdario/mergo` v0.3.16 → `dario.cat/mergo` v1**
  - Module renamed; used in `session/session.go:56` (`Merge` + `WithOverride`, extension capabilities) and `selenoid.go:151` (`Merge`, `selenoid:options`). Check semantics (zero values, slices, maps) – v1 changed some edge cases.
  - Add/extend tests for capability merging before switching.
