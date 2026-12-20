# Money Tracker

Money Tracker tracks monthly allowances, balance adjustments, and audit notes for child accounts.
The server provides a web interface and HTTP endpoints from a single Go binary.

## Design Rationale

- **Single binary**: The build embeds all HTML templates into one executable with no runtime asset files.
- **SQLite WAL storage**: The server stores accounts, notes, and settings in one SQLite database with Write-Ahead Logging and immediate write transactions.
- **Functional core, imperative shell**: Pure packages (`internal/allowance`, `internal/money`, `internal/model`) implement scheduling, 64-bit integer arithmetic for minor units, and domain rules without side effects. Shell packages (`internal/app`, `internal/store`, `internal/web`, `internal/auth`, `internal/fx`) isolate filesystem, network, and timer I/O.
- **Exact money math**: Balances use 64-bit signed integers for minor currency units to prevent floating-point rounding errors.

<details>
<summary>Project Structure</summary>

- `cmd/moneytracker/main.go`: Parses process signals and runs the server entrypoint.
- `internal/allowance`: Calculates monthly allowance schedules and birthday allowance increments with pure functions.
- `internal/app`: Connects configuration, storage, HTTP handlers, background timers, and network listeners.
- `internal/auth`: Authenticates trusted proxy and Tailscale peer requests and checks Same-Origin and CSRF tokens.
- `internal/config`: Parses and checks command flags and `MONEYTRACKER_*` environment variables.
- `internal/fx`: Fetches, caches, and applies exchange rates with exact rational arithmetic.
- `internal/model`: Defines domain types and check rules for accounts, notes, and settings.
- `internal/money`: Parses, formats, and adds 64-bit integer values for minor currency units.
- `internal/store`: Manages SQLite permissions, schema setup, persistence, and allowance payouts.
- `internal/version`: Resolves and formats the embedded build version from `-ldflags` or Go VCS build metadata.
- `internal/web`: Serves HTTP routes, embedded HTML templates, and response security headers.
- `install.sh`: Checks prerequisites, runs tests, and installs the binary atomically.

</details>

## Architecture

```mermaid
flowchart LR
    Browser["Browser"]
    Proxy["Reverse Proxy (TCP)"]
    TSNet["Tailscale tsnet (WhoIs)"]
    Web["web + auth"]
    Store["store (SQLite WAL)"]
    Allowance["allowance (Pure Core)"]
    FX["fx (Frankfurter API)"]

    Browser --> Proxy
    Browser --> TSNet
    Proxy --> Web
    TSNet --> Web
    Web --> Store
    Web --> FX
    Store --> Allowance
```

Requests arrive through a local reverse proxy over TCP or directly over Tailscale `tsnet`.
The `auth` and `web` packages check identity and CSRF tokens before calling `store`, `allowance`, or `fx`.

## Prerequisites and Installation

### Prerequisites

- Go `1.26.1` or newer
- A C compiler (`cc`, `gcc`, `clang`, or a custom `CC` variable) for CGO SQLite3 support

> [!IMPORTANT]
> Set `GOEXPERIMENT=nojsonv2` when building or testing on Go `1.27` or newer.
> The `tailscale.com v1.96.3` dependency depends indirectly on `github.com/go-json-experiment/json`, which requires `nojsonv2` on Go `1.27+`.
> The `./install.sh` script sets `GOEXPERIMENT=nojsonv2` and `CGO_ENABLED=1` automatically.

### Automated Installation

Run `./install.sh` to check prerequisites, run the race-enabled test suite, and install the binary:

```bash
./install.sh --prefix /usr/local
```

The installer builds into a temporary directory, copies the binary to a temporary file inside `<prefix>/bin`, sets mode `0755`, and replaces `moneytracker` atomically.
The build embeds a UTC version string in `YYYY.MM.DD_HHMM-<commit_hash>` format, or `YYYY.MM.DD_HHMM` when no commit hash exists.
Manual `go build` runs from a Git checkout embed the commit timestamp and hash automatically from Go VCS build metadata.
Check the embedded version with `moneytracker --version` or in the footer of the web interface.

Installer options:

- `--prefix DIR`: Set the installation prefix (default `/usr/local`).
- `--check`: Check prerequisites and run tests without installing the binary.
- `--skip-tests`: Skip the test suite during installation or checks.
- `--help` or `-h`: Display installer usage.

```bash
./install.sh --check
./install.sh --prefix "$HOME/.local" --skip-tests
```

### Manual Testing and Build

Run the full test suite with race detection from the repository root:

```bash
GOEXPERIMENT=nojsonv2 CGO_ENABLED=1 go test -race -count=1 ./...
```

Build the binary manually:

```bash
GOEXPERIMENT=nojsonv2 CGO_ENABLED=1 go build -trimpath -o /usr/local/bin/moneytracker ./cmd/moneytracker
```

## Quick Start

By default, `tcp` mode listens on `127.0.0.1:8080` and ignores proxy authentication headers until you set `--trusted_proxies`.
In `tsnet` mode, the server listens on `:80` and authenticates untagged peers via Tailscale `WhoIs`.
It trusts proxy headers only from peers matching `--trusted_proxies` or `--trusted_proxy_tags`, and rejects other tagged nodes.

### Local TCP Behind a Reverse Proxy

Start the server for a reverse proxy running on localhost:

```bash
moneytracker --db_path ./data/moneytracker.db --trusted_proxies 127.0.0.1
```

Configure your reverse proxy to authenticate incoming requests.
Strip incoming `X-Webauth-User` headers from untrusted external clients.
Set the authenticated username in the `--auth_header` HTTP header.

### Tailscale tsnet

Start the server directly on your Tailscale network for native user access via Tailscale `WhoIs`:

```bash
moneytracker --db_path ./data/moneytracker.db --tailscale_dir ./tailscale --tailscale_hostname mt
```

Setting `--tailscale_dir` selects `--listen_mode tsnet` and `--listen_addr :80` automatically.

Pass `--trusted_proxy_tags` to trust a tagged reverse proxy on Tailscale while keeping direct `WhoIs` access for untagged users:

```bash
moneytracker --db_path ./data/moneytracker.db --tailscale_dir ./tailscale --tailscale_hostname mt --trusted_proxy_tags tag:proxy
```

Configure the tagged reverse proxy with these headers:

- Forward `X-Webauth-User` as a single value (or your configured `--auth_header`).
- Forward `X-Forwarded-Proto: https` on HTTPS requests.
- Preserve the public `Host` header for Same-Origin checks.

### Command-Line Account Bootstrap

Create or promote the first administrator on start:

```bash
moneytracker --db_path ./data/moneytracker.db --trusted_proxies 127.0.0.1 --add_admin diana
```

You can also create a standard user on start with `--add_user alice`.
The server skips `--add_user` when that username already exists.

## Configuration

The server reads configuration in strict precedence order:

1. Command flags (including explicit empty flags such as `--source_currencies=""`) override environment variables.
1. `MONEYTRACKER_*` environment variables (including explicit empty values such as `MONEYTRACKER_SOURCE_CURRENCIES=""`) override defaults.
1. Built-in defaults apply when neither a flag nor an environment variable sets the option.

| Command Flag           | Environment Variable              | Default Value                                                                 | Description                                                                                                                |
| ---------------------- | --------------------------------- | ----------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| `--db_path`            | `MONEYTRACKER_DB_PATH`            | Required                                                                      | Path to the SQLite database file                                                                                           |
| `--listen_mode`        | `MONEYTRACKER_LISTEN_MODE`        | `tcp` (`tsnet` if `--tailscale_dir` has a value)                              | Listen mode (`tcp` or `tsnet`)                                                                                             |
| `--listen_addr`        | `MONEYTRACKER_LISTEN_ADDR`        | `127.0.0.1:8080` (`tcp`), `:80` (`tsnet`)                                     | Network address in `host:port` format                                                                                      |
| `--tailscale_dir`      | `MONEYTRACKER_TAILSCALE_DIR`      | Empty                                                                         | State directory for the Tailscale node (required for `tsnet`)                                                              |
| `--tailscale_hostname` | `MONEYTRACKER_TAILSCALE_HOSTNAME` | `mt`                                                                          | Tailscale node hostname (1 to 63 ASCII letters, digits, or internal hyphens)                                               |
| `--auth_header`        | `MONEYTRACKER_AUTH_HEADER`        | `X-Webauth-User`                                                              | HTTP authentication header from trusted proxies                                                                            |
| `--trusted_proxies`    | `MONEYTRACKER_TRUSTED_PROXIES`    | Empty                                                                         | Comma-separated list of trusted proxy IPs or CIDRs                                                                         |
| `--trusted_proxy_tags` | `MONEYTRACKER_TRUSTED_PROXY_TAGS` | Empty                                                                         | Comma-separated Tailscale tags for trusted proxies (`tsnet` mode only, for example `tag:proxy` or `tag:proxy,tag:ingress`) |
| `--timezone`           | `MONEYTRACKER_TIMEZONE`           | `Europe/Zurich`                                                               | IANA timezone for display and scheduling                                                                                   |
| `--currency`           | `MONEYTRACKER_CURRENCY`           | `CHF`                                                                         | Currency label (ISO 4217 code, 3 uppercase letters, required with source currencies)                                       |
| `--source_currencies`  | `MONEYTRACKER_SOURCE_CURRENCIES`  | `USD` if `--currency` uses an ISO 4217 code (3 uppercase letters), else empty | Comma-separated codes for source currencies (ISO 4217, max 20)                                                             |
| `--fx_api_url`         | `MONEYTRACKER_FX_API_URL`         | `https://api.frankfurter.dev/v1/latest`                                       | URL of the exchange rate API (`http` or `https`, no credentials, query, or fragment)                                       |
| `--fx_cache_ttl`       | `MONEYTRACKER_FX_CACHE_TTL`       | `1h`                                                                          | Cache lifetime for fetched exchange rates (`1s` to `168h`)                                                                 |
| `--page_title`         | `MONEYTRACKER_PAGE_TITLE`         | `Money Tracker`                                                               | Title for the web page (max 128 bytes)                                                                                     |
| `--default_note_count` | `MONEYTRACKER_DEFAULT_NOTE_COUNT` | `20`                                                                          | Default number of notes to display (at least `1`)                                                                          |
| `--max_note_count`     | `MONEYTRACKER_MAX_NOTE_COUNT`     | `500`                                                                         | Maximum notes that a query permits (`default_note_count` to `10000`)                                                       |
| `--allowance_author`   | `MONEYTRACKER_ALLOWANCE_AUTHOR`   | `system`                                                                      | Author name for automated allowance notes (max 128 bytes)                                                                  |
| `--birthday_increment` | `MONEYTRACKER_BIRTHDAY_INCREMENT` | `0.00`                                                                        | Birthday allowance increment (zero or positive)                                                                            |
| `--add_user`           | `MONEYTRACKER_ADD_USER`           | Empty                                                                         | Optional username to create on start                                                                                       |
| `--add_admin`          | `MONEYTRACKER_ADD_ADMIN`          | Empty                                                                         | Optional administrator username to create or promote on start                                                              |
| `--read_timeout`       | `MONEYTRACKER_READ_TIMEOUT`       | `15s`                                                                         | Maximum duration to read HTTP requests (`100ms` to `1h`)                                                                   |
| `--write_timeout`      | `MONEYTRACKER_WRITE_TIMEOUT`      | `15s`                                                                         | Maximum duration to write HTTP responses (`100ms` to `1h`)                                                                 |
| `--shutdown_timeout`   | `MONEYTRACKER_SHUTDOWN_TIMEOUT`   | `10s`                                                                         | Maximum duration for a graceful stop (`100ms` to `1h`)                                                                     |
| `--v`                  | `MONEYTRACKER_VERBOSE`            | `0`                                                                           | Logging verbosity level (`0`, `1`, or `2`)                                                                                 |
| `--version`            | None                              | `false`                                                                       | Display the embedded build version and exit                                                                                |

> [!NOTE]
> Eight flags seed initial settings on a new database via `INSERT OR IGNORE`: `--timezone`, `--currency`, `--source_currencies`, `--page_title`, `--default_note_count`, `--max_note_count`, `--allowance_author`, and `--birthday_increment`.
> After the server initializes the database, manage these eight settings on the administration page (`/admin`).
> When an existing database stores a non-ISO currency symbol, the server skips seeding `source_currencies`.

### Configuration Guards

- The server rejects unexpected positional arguments on the command line.
- `--read_timeout`, `--write_timeout`, and `--shutdown_timeout` require values between `100ms` and `1h`.
- `--fx_cache_ttl` requires a value between `1s` and `168h`.
- `--source_currencies` accepts at most `20` unique ISO 4217 codes (3 uppercase letters each).
- `--auth_header` requires a valid RFC 9110 token. It rejects standard HTTP headers: `Host`, `Cookie`, `User-Agent`, `Accept`, `Content-Type`, `Content-Length`, `Transfer-Encoding`, `Connection`, `Origin`, `Referer`, `Sec-Fetch-Site`, `X-Forwarded-For`, and `Authorization`.
- `--trusted_proxies` rejects empty list items, IPv6 zone IDs, and IPv4-mapped IPv6 prefixes shorter than `96` bits.
- `--trusted_proxy_tags` requires `--listen_mode tsnet` and rejects empty list items or space-only values. The parser normalizes tags to lowercase and deduplicates entries. Each tag requires the `tag:` prefix and an ASCII name of `1` to `63` characters (`a-z`, `0-9`, `-`). Each tag name must start with an ASCII letter and must not end with `-`.
- `--v` accepts only `0`, `1`, or `2`.

## HTTP Endpoints and Administration

| Method and Route                          | Access                   | Behavior                                                                                                                                             |
| ----------------------------------------- | ------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /`                                   | Public                   | Displays balances, child accounts, recent notes (`?note_count=N`), and the adjustment form. Triggers due allowance payouts and sets the CSRF cookie. |
| `GET /rates`                              | Public                   | Returns cached exchange rates in JSON (`target`, `rates`, optional `errors`) for configured source currencies.                                       |
| `GET /update?check`, `HEAD /update?check` | User                     | Checks user authentication and returns HTTP 200 OK. Without `check`, returns HTTP 405 Method Not Allowed.                                            |
| `POST /update`                            | User + CSRF              | Records balance adjustments (with optional currency conversion) and an audit note up to 4096 bytes. Redirects with HTTP 303 See Other.               |
| `GET /admin`                              | Administrator (or Setup) | Displays settings, child accounts, and users. Renders the setup form without changing state when zero administrators exist.                          |
| `GET /admin/check`, `HEAD /admin/check`   | Administrator            | Checks administrator authentication and returns HTTP 200 OK. Returns HTTP 403 Forbidden while zero administrators exist.                             |
| `GET /admin/setup`, `HEAD /admin/setup`   | Setup only               | Displays the first-administrator setup form without changing state. Returns HTTP 403 Forbidden once an administrator exists.                         |
| `POST /admin/setup`                       | Setup + CSRF             | Creates or promotes the first administrator, then permanently locks `/admin/setup` with HTTP 403 Forbidden.                                          |
| `POST /admin/settings`                    | Administrator + CSRF     | Updates the eight settings stored in the database.                                                                                                   |
| `POST /admin/kids/create`                 | Administrator + CSRF     | Creates a child account and logs an initial balance note when the initial balance is non-zero.                                                       |
| `POST /admin/kids/update`                 | Administrator + CSRF     | Updates a child account name, monthly allowance, last allowance date, and birthday.                                                                  |
| `POST /admin/kids/delete`                 | Administrator + CSRF     | Deletes a child account.                                                                                                                             |
| `POST /admin/users/create`                | Administrator + CSRF     | Creates a user account with optional administrator rights.                                                                                           |
| `POST /admin/users/update`                | Administrator + CSRF     | Toggles administrator rights. Rejects demoting the last administrator with HTTP 409 Conflict.                                                        |
| `POST /admin/users/delete`                | Administrator + CSRF     | Deletes a user account. Rejects deleting the last administrator with HTTP 409 Conflict.                                                              |

### Zero-Administrator Bootstrap

When zero administrators exist, the home page displays a setup banner linking to `/admin`.
`GET` and `HEAD` requests never change database state.

- When `--trusted_proxies` has values or `tsnet` mode is active, untrusted clients receive HTTP 401 Unauthorized on `/admin` and `/admin/*` paths during zero-administrator bootstrap. In `tsnet` mode, tagged nodes without a matching `--trusted_proxy_tags` entry or `--trusted_proxies` IP receive HTTP 401 Unauthorized.
- `GET /admin`, `HEAD /admin`, `GET /admin/setup`, and `HEAD /admin/setup` display the setup form.
- When an authenticated proxy or Tailscale peer identity exists, the setup form locks the username to that identity.
- `POST /admin/setup` checks the CSRF token and Same-Origin headers, creates or promotes the first administrator atomically, and locks `/admin/setup` permanently with HTTP 403 Forbidden.
- Other `/admin/*` paths return HTTP 403 Forbidden until an administrator exists.

### Monthly Allowances and Birthday Allowance Increments

- **Anchored monthly schedule**: Each child account stores `allowance_day` (`1` to `31`) from its `last_allowance` date. Shorter months clamp to the last calendar day without permanent drift. For example, an anchor on day `31` pays on January `31`, February `28` (or `29`), and March `31`.
- **Automatic payouts**: The server checks due payouts on start, on an hourly timer, and on `GET /`. A safety limit caps catch-up payouts at `1200` events per child account, and an error on one child account does not block other accounts.
- **Birthday allowance increment**: Set an optional birthday month (`1` to `12`) and day (`1` to `31`) on the administration page. Leave both fields empty to unset the birthday. February `29` clamps to February `28` in non-leap years. On a child's birthday, the server adds the birthday allowance increment to the monthly allowance and records an audit note. When a birthday and a monthly allowance fall on the same day, the server applies the birthday allowance increment first.

### Foreign Currency Conversion

- Configure up to `20` source currencies (ISO 4217) with `--source_currencies` or on the administration page. Leave the list empty to disable conversion.
- The stored currency (`--currency`) acts as the target currency and requires an ISO 4217 code (3 uppercase letters) when source currencies exist.
- The browser fetches cached rates from `GET /rates` to display a live conversion preview.
- The server fetches rates from `--fx_api_url`, refuses HTTP redirects, and limits responses to 64 KiB. It coalesces concurrent requests, bounds the cache to `256` entries, and caches positive results for `--fx_cache_ttl`.
- Negative caching stores unsupported currency errors for up to `5m` and unavailable rate errors for up to `30s` (bounded by `--fx_cache_ttl`).
- `POST /update` converts foreign amounts with exact rational arithmetic (`math/big.Rat`) and half-away-from-zero rounding. The server rejects non-zero inputs that round to zero with HTTP 400 Bad Request and checks 64-bit integer overflow. It appends the source amount, currency, and exchange rate to the audit note.

## Security Model and Failure Guards

> [!WARNING]
>
> - `GET /` and `GET /rates` do not require authentication. Protect these routes at your reverse proxy or Tailscale ACLs when balances and notes require privacy.
> - Complete zero-administrator setup immediately, or pass `--add_admin`, before exposing a new database.
> - Running `tcp` mode without `--trusted_proxies` ignores all proxy authentication headers. Once an administrator exists, no user can save adjustments or open `/admin` in that state.

### Authentication and Proxy Trust

- **Trusted proxies**: A peer acts as a trusted proxy when its remote IP matches `--trusted_proxies` or, in `tsnet` mode, its `WhoIs.Node.Tags` matches `--trusted_proxy_tags`. The server reads `--auth_header` (requiring one valid value) and `X-Forwarded-Proto` only from trusted proxies. Tag matching works across IPv4, IPv6, and dynamic Tailscale IPs.
- **Untagged Tailscale peers**: In `tsnet` mode, untagged peers outside `--trusted_proxies` authenticate natively via `WhoIs` (`UserProfile.LoginName`). These peers cannot spoof `--auth_header` or `X-Forwarded-Proto`.
- **Untrusted tagged nodes**: In `tsnet` mode, the server rejects tagged Tailscale nodes without a matching `--trusted_proxy_tags` entry or `--trusted_proxies` IP. Those nodes receive HTTP 401 Unauthorized on authenticated routes and zero-administrator `/admin/*` paths.
- **Last-administrator protection**: The database retains at least one administrator. Requests to delete or demote the last administrator fail with HTTP 409 Conflict.

### Same-Origin and CSRF Protection

- Every state-changing `POST` checks `Sec-Fetch-Site` (`same-origin` or `none`) and `Origin` (exact scheme and host match against `Host`). When neither header exists, the server checks `Referer`.
- Every state-changing `POST` also checks a 64-character CSRF cookie in hex (`moneytracker_csrf`, `HttpOnly`, `SameSite=Strict`, `Secure` on HTTPS) against `csrf_token` in constant time.
- Form handlers cap request bodies at 64 KiB.

### Response Security Headers

Every HTTP response includes these headers:

- `Content-Security-Policy`: Enforces a 128-bit hex nonce per request (`default-src 'none'; script-src 'nonce-<nonce>'; style-src 'nonce-<nonce>'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`).
- `Cache-Control: no-store`: Prevents caching on every response unconditionally.
- `Vary: Cookie, <auth_header>`: Separates responses by cookie and authentication header.
- `X-Frame-Options: DENY`: Blocks framing attacks.
- `X-Content-Type-Options: nosniff`: Blocks MIME type sniffing.
- `Referrer-Policy: same-origin`: Limits referrer data to the same origin.

### Database Permissions and Startup Guards

- The server creates database parent directories with `0750` permissions, creates new SQLite files with `0600` permissions, and preserves permissions on existing database files.
- The server resolves symlinks on parent directories and rejects symlinks on the database file, `-wal` file, and `-shm` file.
- The server requires WAL journal mode on regular files and adds missing columns inside an immediate transaction. Startup fails closed if duplicate usernames or child account names exist.
- The server fails closed on start for invalid configuration, `--add_user` errors (except an existing username), `--add_admin` errors, or initial allowance errors.
- The server handles `SIGINT`, `SIGTERM`, and `SIGHUP`, and a second stop signal exits immediately. On stop, the server cancels the hourly allowance ticker, drains active requests within `--shutdown_timeout`, and closes the listener and database.
