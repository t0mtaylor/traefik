#!/bin/bash
# BOOM Go Test Runner
# Runs tests across all supported Go versions using Docker
#
# Usage: ./test.sh [options]
#   --ghcr    Use pre-built images from ghcr.io (fast, recommended)
#   --docker  Use base Docker images (slow, rebuilds deps each time)
#
# Default: --docker mode

set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GO_DIR="$(dirname "$SCRIPT_DIR")"
ROOT_DIR="$(dirname "$(dirname "$GO_DIR")")"

cd "$GO_DIR"

# Parse arguments
USE_GHCR=false
REGISTRY="${BOOM_REGISTRY:-ghcr.io/t0mtaylor/boom}"

for arg in "$@"; do
    case $arg in
        --ghcr)
            USE_GHCR=true
            ;;
        --docker)
            USE_GHCR=false
            ;;
    esac
done

echo "=========================================="
echo "  BOOM Go Tests"
if [ "$USE_GHCR" = true ]; then
    echo "  Mode: GHCR (pre-built images)"
    echo "  Registry: $REGISTRY"
else
    echo "  Mode: Docker (base images)"
fi
echo "=========================================="
echo ""

# Check if Docker is available
if ! command -v docker &> /dev/null; then
    echo "Error: Docker is not installed or not in PATH"
    exit 1
fi

# Go versions to test (matching test.yml)
GO_VERSIONS=("1.21" "1.22" "1.23")

FAILED=0
PASSED=0

for VERSION in "${GO_VERSIONS[@]}"; do
    echo ""
    echo "=========================================="
    echo "  Go $VERSION"
    echo "=========================================="
    echo ""

    if [ "$USE_GHCR" = true ]; then
        # Use pre-built GHCR image
        IMAGE="${REGISTRY}-go:${VERSION}"
        echo "Using image: $IMAGE"

        # Pull image if needed
        docker pull "$IMAGE" 2>/dev/null || true

        # The GHCR image only has the binaries, not full source
        # For tests, we need to mount the source and run go test
        if docker run --rm \
            -v "$GO_DIR:/app" \
            -w /app \
            "golang:${VERSION}-alpine" \
            sh -c "go mod tidy && go test ./boom/... -v" 2>&1; then
            echo ""
            echo "✓ Go $VERSION: All tests passed"
            ((PASSED++))
        else
            echo ""
            echo "✗ Go $VERSION: Tests failed"
            FAILED=1
        fi

        # Verify the GHCR image works
        echo ""
        echo "Verifying GHCR image..."
        if docker run --rm \
            -v "$ROOT_DIR:/workspace:ro" \
            "$IMAGE" \
            boom-decode --help 2>/dev/null || docker run --rm "$IMAGE" boom-decode 2>&1 | head -1; then
            echo "✓ GHCR image $IMAGE works"
        else
            echo "⚠ GHCR image verification skipped"
        fi
    else
        # Use base Docker image
        if docker run --rm \
            -v "$GO_DIR:/app" \
            -w /app \
            "golang:${VERSION}-alpine" \
            sh -c "go mod tidy && go test ./boom/... -v" 2>&1; then
            echo ""
            echo "✓ Go $VERSION: All tests passed"
            ((PASSED++))
        else
            echo ""
            echo "✗ Go $VERSION: Tests failed"
            FAILED=1
        fi
    fi

    echo ""
done

echo "=========================================="
echo "  Results: $PASSED/${#GO_VERSIONS[@]} versions passed"
if [ $FAILED -eq 0 ]; then
    echo "  All tests passed across all Go versions!"
else
    echo "  Some tests failed!"
    exit 1
fi
echo "=========================================="
