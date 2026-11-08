#!/bin/bash
# BOOM Go Benchmark Runner (Docker)
# Runs benchmarks using Docker for Go

set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GO_DIR="$(dirname "$SCRIPT_DIR")"

cd "$GO_DIR"

echo "=========================================="
echo "  BOOM Go Benchmarks (Docker)"
echo "=========================================="
echo ""

# Go versions to test
GO_VERSIONS=("1.21" "1.22" "1.23")

for VERSION in "${GO_VERSIONS[@]}"; do
    echo ""
    echo "=========================================="
    echo "  Go $VERSION"
    echo "=========================================="
    echo ""

    docker run --rm \
        -v "$GO_DIR:/app:ro" \
        -w /app \
        "golang:${VERSION}-alpine" \
        sh -c "go mod tidy 2>/dev/null; go test ./boom/... -bench=. -benchmem -count=1" 2>&1

    echo ""
done

echo "=========================================="
echo "  All Go benchmarks complete!"
echo "=========================================="
