#!/usr/bin/env bash
set -euo pipefail

PREFIX="/usr/local"
CHECK_ONLY=0
SKIP_TESTS=0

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

while [[ $# -gt 0 ]]; do
  case "$1" in
    --prefix)
      if [[ $# -lt 2 ]]; then
        echo "Error: The --prefix option requires a directory path." >&2
        exit 1
      fi
      PREFIX="$2"
      shift 2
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
      echo "Error: Unknown option $1." >&2
      show_help >&2
      exit 1
      ;;
  esac
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Check that the Go compiler exists.
if ! command -v go >/dev/null 2>&1; then
  echo "Error: The system cannot find the Go compiler." >&2
  exit 1
fi

# Check that a C compiler exists for SQLite.
if ! command -v cc >/dev/null 2>&1 && ! command -v gcc >/dev/null 2>&1; then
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
  echo "All prerequisite checks and tests passed."
  exit 0
fi

BUILD_DIR="$(mktemp -d)"
trap 'rm -rf "${BUILD_DIR}"' EXIT

echo "The installer builds moneytracker."
(
  cd "${SCRIPT_DIR}"
  GOEXPERIMENT=nojsonv2 CGO_ENABLED=1 go build -trimpath -o "${BUILD_DIR}/moneytracker" ./cmd/moneytracker
)

BIN_DIR="${PREFIX}/bin"
mkdir -p "${BIN_DIR}"
cp "${BUILD_DIR}/moneytracker" "${BIN_DIR}/moneytracker"
chmod 0755 "${BIN_DIR}/moneytracker"

echo "The installer copied moneytracker to ${BIN_DIR}/moneytracker."
