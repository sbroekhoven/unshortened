# unshortened

A small web app that shows where a short link really goes. Paste a URL and
unshortened follows every redirect step by step, showing the URL, HTTP status
code, protocol and TLS version of each hop, and flags hops where HTTPS was
downgraded to HTTP, without opening the final page in your browser.

**Try it at <https://unshorten.suspiciousbytes.com>**, a
[suspiciousbytes.com](https://suspiciousbytes.com) project.

Built with Go's standard library and [Pico CSS](https://picocss.com/). The
redirect lookups use
[sbroekhoven/redirects](https://github.com/sbroekhoven/redirects).

## Running with Docker

A container image is published to the GitHub Container Registry:

```bash
docker run -d -p 8080:8080 ghcr.io/sbroekhoven/unshortened:latest
```

Then open <http://localhost:8080>.

Or use Docker Compose:

```bash
cp .env.example .env   # adjust as needed
docker compose up -d
```

The image has a `HEALTHCHECK` that calls the app's `/healthz` endpoint.

## Running a release binary

Download the archive for your platform from the
[releases page](https://github.com/sbroekhoven/unshortened/releases), unpack it
and run `./unshortened`. Then open <http://localhost:8432>.

The archive also contains `.env.example`, which is meant for Docker and sets
`PORT=8080`. If you copy it to `.env` next to the binary, the binary listens
on 8080 instead.

## Running from source

Requires Go 1.26 or newer. The templates and stylesheets are built into the
binary, so it runs from any directory:

```bash
go run .
```

Then open <http://localhost:8432>.

## Configuration

Settings are read from environment variables, or from a `.env` file in the
working directory if one exists.

| Variable                 | Default       | Description |
|--------------------------|---------------|-------------|
| `SITE_TITLE`             | `Unshortened` | Title shown in the page header and tab. |
| `SITE_URL`               | (empty)       | Public address of the site, like `https://unshorten.suspiciousbytes.com`. Used for the canonical link, so search engines know the main address. Left out when empty. |
| `TINYLYTICS_SITE`        | (empty)       | Site ID for [Tinylytics](https://tinylytics.app) analytics. Adds the tracking script and allows `tinylytics.app` in the Content-Security-Policy. Analytics is off when empty. |
| `PORT`                   | `8432`        | Port the server listens on. The Docker image and Compose file use `8080`. |
| `RATE_LIMIT_PER_MINUTE`  | `10`          | Lookups per minute for each visitor IP. `0` turns the limit off. |
| `RATE_LIMIT_BURST`       | `5`           | Lookups a visitor can do at once before the per-minute limit applies. |
| `MAX_CONCURRENT_LOOKUPS` | `20`          | Lookups running at the same time, for all visitors together. Further requests get a "busy" page (503). |
| `TRUST_PROXY`            | `false`       | Set to `true` behind a reverse proxy, so the visitor IP for logging and rate limiting comes from `X-Forwarded-For`. Don't enable it without a proxy, or visitors can fake their IP. |

## Abuse protection

The app fetches URLs that visitors enter, so it refuses:

- private, loopback, link-local and other non-public addresses, including
  hostnames that resolve to them and NAT64 addresses
- ports other than 80 and 443
- more than 20 redirects, more than 10 seconds per hop, or more than 20
  seconds for the whole lookup

Each visitor IP is rate limited (see the configuration above).

## Running behind a reverse proxy

The app sends its own content security headers, such as the
Content-Security-Policy, so don't add a second CSP in the proxy: the browser
would apply both and the stricter one wins.

The proxy should:

- handle TLS and redirect HTTP to HTTPS
- set HSTS (the app also sends it when the proxy reports HTTPS)
- pass `X-Forwarded-Proto` and `X-Forwarded-For`, appending the client
  address to `X-Forwarded-For` (most proxies do this by default)

Set `TRUST_PROXY=true`, so the app uses the visitor's IP and not the proxy's
for logging and rate limiting.

## Releases

Every push to `main` publishes the `latest` image. Pushing a version tag
creates a release:

```bash
git tag v1.2.0
git push origin v1.2.0
```

This publishes the image tags `1.2.0` and `1.2`, and
[GoReleaser](https://goreleaser.com/) creates a
[GitHub release](https://github.com/sbroekhoven/unshortened/releases) with
binaries for Linux, macOS and Windows (amd64 and arm64). The binaries contain
the templates and stylesheets, so they run on their own.

Dependabot keeps Go modules, the Docker base image and GitHub Actions up to
date. Patch and minor updates of Go modules and the Docker base image are
merged automatically once the tests and the image build pass. GitHub Actions
updates are left for a manual review.

## License

[MIT](LICENSE)
