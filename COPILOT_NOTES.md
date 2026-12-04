# Selenoid – Working Notes

> Keep this file updated with new findings while working on the repo.

## What is it?
- Fork of `aerokube/selenoid` (upstream is **unmaintained**), maintained as `telekom-mms/selenoid`.
- Go implementation of a Selenium hub: starts one browser **Docker container** (or local driver process) per session and proxies WebDriver requests to it.
- Selenoid itself runs in a container and controls Docker via the mounted `/var/run/docker.sock` (Docker-out-of-Docker, sibling containers).
- Go module name is still `github.com/aerokube/selenoid` (do not rename imports!).

## Tech / Build
- Go `1.25.x` (`go.mod`), Docker SDK `github.com/docker/docker v28`.
- Go is **not** installed locally (Windows) → builds/tests run in GitHub Actions.
- `ci/test.sh`: `go test -tags 's3 metadata' -race ...` + `govulncheck` (exclusions in `.govuln_exclude`).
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

## Tests
- `selenoid_test.go`, `service_test.go`, `config_test.go`, `utils_test.go`, `s3_test.go` (tag `s3`).
- Docker API is mocked via `httptest` (`service_test.go` points `DOCKER_HOST` to the mock server) – no real Docker required.

## Recent Changes in the Fork
- Docker API version negotiation instead of a fixed old version (fixes "client version too old").
- Go upgrade, release/build workflows switched to GHCR.
