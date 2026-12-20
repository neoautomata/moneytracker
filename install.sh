#!/usr/bin/env bash
set -euo pipefail

PREFIX="/usr/local"
CHECK_ONLY=0
SKIP_TESTS=0
MIN_GO_MAJOR=1
MIN_GO_MINOR=26
MIN_GO_PATCH=1
MIN_GO_VERSION="${MIN_GO_MAJOR}.${MIN_GO_MINOR}.${MIN_GO_PATCH}"
BUILD_DIR=""
TMP_BIN=""

cleanup() {
  if [[ -n "${TMP_BIN}" && -e "${TMP_BIN}" ]]; then
    rm -f "${TMP_BIN}"
  fi
  if [[ -n "${BUILD_DIR}" && -d "${BUILD_DIR}" ]]; then
    rm -rf "${BUILD_DIR}"
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

show_help() {
  cat <<'EOF'
Usage: install.sh [--prefix DIR] [--check] [--skip-tests] [--help]

Install the moneytracker binary.

Options:
  --prefix DIR    Set the target directory. The default is /usr/local.
  --check         Check prerequisites and run tests without installing the binary.
  --skip-tests    Skip the test suite.
  --help          Display this help message.
EOF
}

validate_prefix() {
  local value="$1"
  if [[ -z "${value//[[:space:]]/}" ]]; then
    echo "Error: The --prefix option requires a non-empty directory path." >&2
    exit 1
  fi
  if [[ "${value}" == -* ]]; then
    echo "Error: The --prefix value cannot start with a hyphen." >&2
    exit 1
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --prefix)
      if [[ $# -lt 2 ]]; then
        echo "Error: The --prefix option requires a directory path." >&2
        exit 1
      fi
      validate_prefix "$2"
      PREFIX="$2"
      shift 2
      ;;
    --prefix=*)
      PREFIX_ARG="${1#--prefix=}"
      validate_prefix "${PREFIX_ARG}"
      PREFIX="${PREFIX_ARG}"
      shift
      ;;
    --check)
      CHECK_ONLY=1
      shift
      ;;
    --skip-tests)
      SKIP_TESTS=1
      shift
      ;;
    --help|-h)
      show_help
      exit 0
      ;;
    *)
      echo "Error: The installer does not recognize option $1." >&2
      show_help >&2
      exit 1
      ;;
  esac
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Check that the Go compiler exists and meets the minimum version.
if ! command -v go >/dev/null 2>&1; then
  echo "Error: The system cannot find the Go compiler." >&2
  exit 1
fi

GO_VERSION_RAW="$(go env GOVERSION)"
if [[ "${GO_VERSION_RAW}" =~ ^go([0-9]+)\.([0-9]+)(\.([0-9]+))? ]]; then
  GO_MAJOR="${BASH_REMATCH[1]}"
  GO_MINOR="${BASH_REMATCH[2]}"
  GO_PATCH="${BASH_REMATCH[4]:-0}"
else
  echo "Error: The installer cannot parse Go version ${GO_VERSION_RAW}." >&2
  exit 1
fi

if (( 10#${GO_MAJOR} < MIN_GO_MAJOR )) ||
   (( 10#${GO_MAJOR} == MIN_GO_MAJOR && 10#${GO_MINOR} < MIN_GO_MINOR )) ||
   (( 10#${GO_MAJOR} == MIN_GO_MAJOR && 10#${GO_MINOR} == MIN_GO_MINOR && 10#${GO_PATCH} < MIN_GO_PATCH )); then
  echo "Error: The installer requires Go ${MIN_GO_VERSION} or newer. The system has ${GO_VERSION_RAW}." >&2
  exit 1
fi

# Check that a C compiler exists for SQLite.
if [[ -n "${CC:-}" ]]; then
  cc_bin=""
  read -r cc_bin _ <<< "${CC}" || true
  if [[ -z "${cc_bin}" ]] || ! command -v "${cc_bin}" >/dev/null 2>&1; then
    echo "Error: The system cannot find the C compiler ${CC}." >&2
    exit 1
  fi
elif command -v gcc >/dev/null 2>&1; then
  :
elif command -v cc >/dev/null 2>&1; then
  export CC=cc
elif command -v clang >/dev/null 2>&1; then
  export CC=clang
else
  echo "Error: The system cannot find a C compiler." >&2
  exit 1
fi

echo "The installer checked all prerequisites."

if [[ ${SKIP_TESTS} -eq 0 ]]; then
  echo "The installer runs the test suite."
  (
    cd "${SCRIPT_DIR}"
    GOEXPERIMENT=nojsonv2 CGO_ENABLED=1 go test -race -count=1 ./...
  )
fi

if [[ ${CHECK_ONLY} -eq 1 ]]; then
  if [[ ${SKIP_TESTS} -eq 1 ]]; then
    echo "All prerequisite checks passed. The installer skipped the test suite."
  else
    echo "All prerequisite checks and tests passed."
  fi
  exit 0
fi

BUILD_DIR="$(mktemp -d)"

BUILD_TIMESTAMP="$(date -u +%Y.%m.%d_%H%M)"
BUILD_VERSION="${BUILD_TIMESTAMP}"
if command -v git >/dev/null 2>&1; then
  COMMIT_HASH="$(git -C "${SCRIPT_DIR}" rev-parse --short=7 HEAD 2>/dev/null || true)"
  if [[ "${COMMIT_HASH}" =~ ^[0-9a-fA-F]{7,}$ ]]; then
    COMMIT_HASH="$(printf '%s' "${COMMIT_HASH}" | tr '[:upper:]' '[:lower:]')"
    BUILD_VERSION="${BUILD_TIMESTAMP}-${COMMIT_HASH}"
  fi
fi

echo "The installer builds moneytracker (${BUILD_VERSION})."
(
  cd "${SCRIPT_DIR}"
  GOEXPERIMENT=nojsonv2 CGO_ENABLED=1 go build -trimpath -ldflags "-X github.com/neoautomata/moneytracker/internal/version.buildVersion=${BUILD_VERSION}" -o "${BUILD_DIR}/moneytracker" ./cmd/moneytracker
)

while [[ "${PREFIX}" != "/" && "${PREFIX}" == */ ]]; do
  PREFIX="${PREFIX%/}"
done
if [[ "${PREFIX}" == "/" ]]; then
  BIN_DIR="/bin"
else
  BIN_DIR="${PREFIX}/bin"
fi

mkdir -p "${BIN_DIR}"
TMP_BIN="$(mktemp "${BIN_DIR}/.moneytracker.XXXXXX")"
cp "${BUILD_DIR}/moneytracker" "${TMP_BIN}"
chmod 0755 "${TMP_BIN}"
mv -f "${TMP_BIN}" "${BIN_DIR}/moneytracker"
TMP_BIN=""

echo "The installer installed moneytracker to ${BIN_DIR}/moneytracker."
