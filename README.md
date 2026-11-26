# Money Tracker

## Purpose

Money Tracker records allowances and balances for children.
The system provides a web interface and an HTTP API.
Parents can track money balances and log notes.

## Design Rationale

The server separates pure business rules from system side effects.
The allowance calculation engine uses pure functions.
The money package uses 64-bit integers for minor currency units.
Integer arithmetic prevents decimal rounding errors.
The web handlers use HTML templates to prevent script injection.
Cross-Site Request Forgery (CSRF) tokens protect all state changes.

## Project Structure

The repository uses the standard Go layout:

- `go.mod` and `go.sum`: Define the `github.com/neoautomata/moneytracker` module and dependency checksums.
- `cmd/moneytracker/main.go`: Starts the application entrypoint and handles termination signals.
- `internal/allowance`: Calculates monthly allowance schedules and birthday increments with pure functions.
- `internal/app`: Connects configuration, storage, web handlers, background timers, and network listeners.
- `internal/auth`: Authenticates proxy requests and checks CSRF tokens.
- `internal/config`: Parses and checks command flags and environment variables.
- `internal/fx`: Fetches, caches, and applies currency exchange rates with exact rational arithmetic.
- `internal/model`: Defines domain entities and rules for accounts, notes, and settings.
- `internal/money`: Parses and formats 64-bit integers for currency values.
- `internal/store`: Manages SQLite schema initialization, persistence, and allowance payouts.
- `internal/web`: Serves HTTP routes, embedded HTML templates, and security headers.
- `install.sh`: Checks prerequisites, runs tests, and installs the binary.

## Installation

### Prerequisites

- Go 1.26 or newer
- A C compiler such as GCC or Clang for SQLite support

### Automated Installation

Run the installer script to check prerequisites, run tests, and install the application:

```bash
./install.sh --prefix /usr/local
```

You can test the build without installation:

```bash
./install.sh --check
```

### Manual Testing

Run the full test suite with race detection from the repository root:

```bash
GOEXPERIMENT=nojsonv2 CGO_ENABLED=1 go test -race -count=1 ./...
```

### Manual Build

Run the following build command from the repository root:

```bash
GOEXPERIMENT=nojsonv2 CGO_ENABLED=1 go build -trimpath -o /usr/local/bin/moneytracker ./cmd/moneytracker
```

## Usage

### Start with Local TCP

Start the server on port 8080:

```bash
moneytracker --db_path ./data/moneytracker.db --listen_mode tcp --listen_addr :8080
```

### Start with Tailscale tsnet

Start the server on Tailscale:

```bash
moneytracker --db_path ./data/moneytracker.db --listen_mode tsnet --tailscale_dir ./tailscale --tailscale_hostname mt
```

### Bootstrap User Account

Add an initial user on server start:

```bash
moneytracker --db_path ./data/moneytracker.db --add_user alice
```

### Bootstrap Administrator Account

Add or promote an initial administrator on server start:

```bash
moneytracker --db_path ./data/moneytracker.db --add_admin diana
```

## Configuration Options

You can configure Money Tracker with command flags or environment variables.
Command flags take precedence over environment variables.
Environment variables take precedence over default settings.

| Command Flag | Environment Variable | Default Value | Description |
|---|---|---|---|
| `--db_path` | `MONEYTRACKER_DB_PATH` | (Required) | Path to the SQLite database file |
| `--listen_mode` | `MONEYTRACKER_LISTEN_MODE` | `tcp` | Network listen mode (`tcp` or `tsnet`) |
| `--listen_addr` | `MONEYTRACKER_LISTEN_ADDR` | `:8080` | Network address for incoming requests |
| `--tailscale_dir` | `MONEYTRACKER_TAILSCALE_DIR` | Empty | State directory for the Tailscale node |
| `--tailscale_hostname` | `MONEYTRACKER_TAILSCALE_HOSTNAME` | `mt` | Hostname on the Tailscale network |
| `--auth_header` | `MONEYTRACKER_AUTH_HEADER` | `X-Webauth-User` | Name of the HTTP authentication header |
| `--trusted_proxies` | `MONEYTRACKER_TRUSTED_PROXIES` | Empty | Comma-separated list of trusted proxy CIDRs |
| `--timezone` | `MONEYTRACKER_TIMEZONE` | `Europe/Zurich` | Timezone for display and scheduling |
| `--currency` | `MONEYTRACKER_CURRENCY` | `CHF` | Currency label for ledger entries |
| `--source_currencies` | `MONEYTRACKER_SOURCE_CURRENCIES` | `USD` | Comma-separated list of source currency codes for conversion |
| `--fx_api_url` | `MONEYTRACKER_FX_API_URL` | `https://api.frankfurter.dev/v1/latest` | Exchange rate API endpoint URL |
| `--fx_cache_ttl` | `MONEYTRACKER_FX_CACHE_TTL` | `1h` | Cache duration for fetched exchange rates |
| `--page_title` | `MONEYTRACKER_PAGE_TITLE` | `Money Tracker` | Title for the web page |
| `--default_note_count` | `MONEYTRACKER_DEFAULT_NOTE_COUNT` | `20` | Default number of notes to display |
| `--max_note_count` | `MONEYTRACKER_MAX_NOTE_COUNT` | `500` | Maximum number of notes that a query permits |
| `--allowance_author` | `MONEYTRACKER_ALLOWANCE_AUTHOR` | `system` | Author name for automated allowance notes |
| `--birthday_increment` | `MONEYTRACKER_BIRTHDAY_INCREMENT` | `0.00` | Birthday allowance increment |
| `--add_user` | `MONEYTRACKER_ADD_USER` | Empty | Username to add on start |
| `--add_admin` | `MONEYTRACKER_ADD_ADMIN` | Empty | Administrator username to add or promote on start |
| `--read_timeout` | `MONEYTRACKER_READ_TIMEOUT` | `15s` | Maximum duration to read HTTP requests |
| `--write_timeout` | `MONEYTRACKER_WRITE_TIMEOUT` | `15s` | Maximum duration to write HTTP responses |
| `--shutdown_timeout` | `MONEYTRACKER_SHUTDOWN_TIMEOUT` | `10s` | Maximum duration for graceful server stop |
| `--v` | `MONEYTRACKER_VERBOSE` | `0` | Logging verbosity level from 0 to 2 |

## Database Initialization and Permissions

The server creates database parent directories with 0750 permissions.
Newly created SQLite database files receive 0600 permissions.
The server preserves permissions on existing database files.

When the server starts, it checks database tables inside an immediate transaction.
The server adds missing columns to user and child account tables.
The server creates unique indexes for usernames and child account names.
If duplicate rows exist in pre-existing tables, the server stops on start to prevent data corruption.
The server seeds missing system settings with default values.
The server checks stored settings and applies due allowance payouts before it serves requests.

## Administration Interface

Money Tracker provides a configuration interface under `/admin`.
Only authenticated users with administrator rights can access `/admin`.
Users without administrator rights receive HTTP status 403 Forbidden.
When an authenticated administrator opens the home page, a banner at the top links to `/admin`.

### Administration Routes

- `GET /admin` displays system settings, child accounts, and user accounts.
- `GET /admin/check` and `HEAD /admin/check` check administrator authentication.
- `POST /admin/settings` updates system configuration values.
- `POST /admin/kids/create` creates a new child account.
- `POST /admin/kids/update` updates a child account.
- `POST /admin/kids/delete` deletes a child account.
- `POST /admin/users/create` creates a new user account.
- `POST /admin/users/update` toggles administrator rights for a user.
- `POST /admin/users/delete` deletes a user account.

### Last Administrator Protection

The database always retains at least one administrator account.
The server rejects requests to delete or demote the last administrator with an error.

### Zero-Administrator Bootstrap

When no administrator accounts exist, the home page displays an informational banner.
The banner directs users to the administration interface.

#### Automatic Proxy Initialization

When an authenticated proxy request arrives at a database with zero administrators, the server initializes that user as the first administrator.
The server requires the client to connect through a configured trusted proxy.
The server rejects untrusted client headers.
After account initialization, the server serves the administration interface.

#### Interactive Administration Initialization

When no proxy header exists and zero administrators exist, the administration page serves an initialization form.
The form creates the initial administrator account.
The initialization form enforces CSRF protection.
Subpaths under administration redirect to `/admin`.
Other requests that change state return HTTP status 403 Forbidden until an administrator exists.
After the server initializes the first administrator, the setup endpoint locks permanently and returns HTTP 403 Forbidden.

### Birthday Allowance Increment

You can configure birthdays for child accounts in `/admin`.
Enter the birthday month (1 to 12) and day (1 to 31).
Leave both fields empty to keep the birthday unset.
The server rejects partial or invalid calendar dates.

When a child reaches their birthday, the server increases the child allowance by `--birthday_increment`.
When a birthday and a monthly allowance occur on the same day, the server applies the birthday increase first.
The server records an audit note for each birthday increase.

### Currency Conversion

You can configure one or more source currencies with `--source_currencies` or in `/admin`.
The target currency is always the configured stored currency (`--currency`).
Leave source currencies empty to disable conversion.

When source currencies exist, each child adjustment input displays a currency selector.
The browser loads cached rates from `GET /rates` and displays a live preview before you save.
The server fetches exchange rates from the configured Frankfurter-compatible API (`--fx_api_url`) and caches each rate for `--fx_cache_ttl`.
When you save a foreign currency adjustment, the server converts the amount with exact rational arithmetic and half-away-from-zero rounding.
The server appends the original amount, source currency, and exchange rate to the audit note.

### Reverse Proxy Configuration

Configure your reverse proxy to authenticate incoming requests before it forwards them to Money Tracker.
Configure the proxy to set the username in the header that `--auth_header` specifies (default `X-Webauth-User`).
Always configure `--trusted_proxies` when you deploy behind a reverse proxy.
The server rejects proxy requests from addresses outside `--trusted_proxies`.
Configure the proxy to strip untrusted incoming `X-Webauth-User` headers from external clients.

## Security Model

### Authentication

Money Tracker expects a reverse proxy or Tailscale network for user authentication.
The proxy supplies the username in the configured HTTP header.
When you configure trusted proxies, the server checks the remote IP address.
Requests from untrusted addresses receive HTTP status 401 Unauthorized.
Unauthenticated users cannot change account balances.

### CSRF Protection

The server uses double-submit cookie tokens for state changes.
Every user session receives a cryptographically random token in an HTTP cookie.
The token uses `SameSite=Strict` and `HttpOnly` attributes.
Forms must include the matching token in hidden input fields.
The server checks same-origin headers before it accepts balance changes.

### Security Headers

Every HTTP response includes protective headers:

- `X-Content-Type-Options: nosniff` stops MIME type sniffing.
- `X-Frame-Options: DENY` stops framing attacks.
- `Referrer-Policy: same-origin` limits how the browser sends referrer data.
- `Cache-Control: no-store` prevents caching of sensitive endpoints.
