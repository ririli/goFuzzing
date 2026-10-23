#!/usr/bin/env bash
# Compare implementation cost with identical fixtures; never instrument or
# execute a real project's test binaries. All outputs stay in a fresh /tmp dir.
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
case "$root" in /mnt/*) echo "Run benchmarks in the WSL Linux filesystem" >&2; exit 2;; esac
baseline=${1:-3550d49}
git -C "$root" rev-parse --verify "$baseline^{commit}" >/dev/null
output=$(mktemp -d /tmp/gopie-benchmark.XXXXXX)
mkdir "$output/baseline"
git -C "$root" archive "$baseline" | tar -x -C "$output/baseline"
cp "$root/pkg/fuzzer/corpus_benchmark_test.go" "$output/baseline/pkg/fuzzer/"
cp "$root/pkg/goroutine/infer_benchmark_test.go" "$output/baseline/pkg/goroutine/"
go version >"$output/versions.txt"
git -C "$root" rev-parse HEAD >>"$output/versions.txt"
git -C "$root" rev-parse "$baseline" >>"$output/versions.txt"
echo "Results: $output"
for version in baseline current; do
    source_dir="$root"
    if [[ "$version" == baseline ]]; then source_dir="$output/baseline"; fi
    echo "Benchmarking $version"
    (
        cd "$source_dir"
        go test ./pkg/fuzzer ./pkg/goroutine -run '^$' \
            -bench '^(BenchmarkCorpusPerformance|BenchmarkSiblingPerformance)$' \
            -benchtime=1x -count=3 -benchmem
    ) | tee "$output/$version.txt"
done
