#!/bin/bash
# BOOM Go Benchmark Runner

set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GO_DIR="$(dirname "$SCRIPT_DIR")"

cd "$GO_DIR"

echo "=========================================="
echo "  BOOM Go Benchmarks"
echo "=========================================="
echo ""

# Run tests first
echo "Running tests..."
go test ./boom/... -v 2>&1 | head -50
echo ""

# Run benchmarks
echo "=========================================="
echo "  Performance Benchmarks"
echo "=========================================="
echo ""

# Extended warmup with multiple trials for stable results
go test ./boom/... -bench=. -benchmem -benchtime=2s -count=5 2>&1 | grep -E "Benchmark|ok|PASS|FAIL"

echo ""
echo "=========================================="
echo "  Benchmark Complete!"
echo "=========================================="
