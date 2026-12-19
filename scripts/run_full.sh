#!/usr/bin/env bash
# Recursively run GoPie full fuzzing for Linux test binaries.

set -euo pipefail

usage() {
    cat <<'EOF'
Usage:
  bash scripts/run_full.sh --bin-dir DIR --out-dir DIR [options]

Options:
  --bin-dir DIR             Directory containing Linux test binaries
  --out-dir DIR             Directory for logs and aggregated reports
  --granularity MODE        goroutine only
  --timeout SECONDS         Per-execution timeout (default: 60)
  --fuzz-time SECONDS       Per-test fuzzing session limit (default: 0, unlimited)
  --recover-timeout SECONDS Recovery timeout (default: 200)
  --feature MODE            full, nosched, random, or mu (default: full)
  --disable-inference LIST  Comma-separated inference rules to disable (default: all enabled)
  --no-entry-reduction      Keep ancestor entry targets for G-mode comparison
  --timeout-policy MODE     downweight (default), prune or off for two-hop entry timeouts
  --ssa-mode MODE           prune (G default), record or off for SSA entry filtering
  --ssa-file FILE           SSA manifest (default: BIN_DIR/.gopie-ssa.json)
  --seed N                  Selection seed for --feature random (default: 1)
  --test-filter REGEX       Run only tests whose original name matches REGEX
  --test-group-bin PATH     Test binary path relative to --bin-dir
  --test-group REGEX        Group matching tests in that binary (requires --test-group-bin)
  --test-repeat N           Rounds per group process (default: 1; >1 uses natural replay)
  --resume                  Skip completed binaries and resume pending first-dispatch coverage
  -h, --help                Show this help
EOF
}

bin_dir="testbins/nonblocking"
out_dir=""
granularity="goroutine"
timeout_seconds=60
fuzz_time_seconds=0
recover_timeout_seconds=200
feature=""
disable_inference=""
no_entry_reduction=false
timeout_policy=downweight
ssa_mode=""
ssa_file=""
seed=""
test_filter=""
group_bin=""
group_pattern=""
group_repeat=""
resume=false

while (($# > 0)); do
    case "$1" in
        --bin-dir) bin_dir=${2:?missing value for --bin-dir}; shift 2 ;;
        --out-dir) out_dir=${2:?missing value for --out-dir}; shift 2 ;;
        --granularity) granularity=${2:?missing value for --granularity}; shift 2 ;;
        --timeout) timeout_seconds=${2:?missing value for --timeout}; shift 2 ;;
        --fuzz-time) fuzz_time_seconds=${2:?missing value for --fuzz-time}; shift 2 ;;
        --recover-timeout) recover_timeout_seconds=${2:?missing value for --recover-timeout}; shift 2 ;;
        --feature) feature=${2:?missing value for --feature}; shift 2 ;;
        --disable-inference) disable_inference=${2?missing value for --disable-inference}; shift 2 ;;
        --disable-inference=*) disable_inference=${1#*=}; shift ;;
        --no-entry-reduction) no_entry_reduction=true; shift ;;
        --timeout-policy) timeout_policy=${2:?missing timeout policy}; shift 2 ;;
        --ssa-mode) ssa_mode=${2:?missing SSA mode}; shift 2 ;;
        --ssa-file) ssa_file=${2:?missing SSA file}; shift 2 ;;
        --seed) seed=${2:?missing value for --seed}; shift 2 ;;
        --test-filter) test_filter=${2:?missing value for --test-filter}; shift 2 ;;
        --test-group-bin) group_bin=${2:?missing value for --test-group-bin}; shift 2 ;;
        --test-group) group_pattern=${2:?missing value for --test-group}; shift 2 ;;
        --test-repeat) group_repeat=${2:?missing value for --test-repeat}; shift 2 ;;
        --resume) resume=true; shift ;;
        -h|--help) usage; exit 0 ;;
        *) echo "ERROR: unknown argument: $1" >&2; usage >&2; exit 2 ;;
    esac
done

if [[ -z "$out_dir" ]]; then
    echo "ERROR: --out-dir is required" >&2
    usage >&2
    exit 2
fi
if [[ "$granularity" != "goroutine" ]]; then
    echo "ERROR: --granularity must be goroutine" >&2
    exit 2
fi

case "$timeout_policy" in downweight|prune|off) ;; *) echo "Invalid --timeout-policy" >&2; exit 2 ;; esac
if [[ -z "$ssa_mode" ]]; then
    ssa_mode=off
    if [[ "$feature" != mu && "$feature" != nosched ]]; then
        ssa_mode=prune
        if [[ -z "$ssa_file" && ! -f "$bin_dir/.gopie-ssa.json" ]]; then
            echo "WARNING: no SSA manifest in $bin_dir, keeping all entries" >&2
            ssa_mode=off
        fi
    fi
fi
case "$ssa_mode" in off|record|prune) ;; *) echo "Invalid --ssa-mode" >&2; exit 2 ;; esac
policy_args=(--timeout-policy "$timeout_policy" --ssa-mode "$ssa_mode")
if [[ "$ssa_mode" != off ]]; then
    ssa_file=${ssa_file:-"$bin_dir/.gopie-ssa.json"}
    policy_args+=(--ssa-file "$ssa_file")
fi

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root_dir=$(cd -- "$script_dir/.." && pwd)
fuzz_bin="$root_dir/bin/fuzz"
for value in "$timeout_seconds" "$recover_timeout_seconds"; do
    [[ "$value" =~ ^[1-9][0-9]*$ ]] || { echo "ERROR: timeouts must be positive integers" >&2; exit 2; }
done
[[ "$fuzz_time_seconds" =~ ^(0|[1-9][0-9]*)$ ]] || { echo "ERROR: --fuzz-time must be a nonnegative integer" >&2; exit 2; }

if [[ ! -d "$bin_dir" ]]; then
    echo "ERROR: binary directory not found: $bin_dir" >&2
    exit 1
fi
if [[ ! -x "$fuzz_bin" ]]; then
    echo "ERROR: Linux fuzz executable not found: $fuzz_bin" >&2
    echo "Build it first: go build -o ./bin ./cmd/..." >&2
    exit 1
fi

inference_args=()
if [[ -n "$disable_inference" ]]; then
    disable_inference=$("$fuzz_bin" --task validate-inference --disable-inference="$disable_inference") || exit 2
    inference_args=(--disable-inference "$disable_inference")
fi

mkdir -p -- "$out_dir"
bin_dir=$(realpath -- "$bin_dir")
out_dir=$(realpath -- "$out_dir")
done_dir="$out_dir/.done"
inference_config="$out_dir/.disabled-inference"
entry_reduction_marker="$out_dir/.no-entry-reduction"
if $resume; then
    recorded_inference=""
    if [[ -f "$inference_config" ]]; then
        recorded_inference=$(cat -- "$inference_config")
    fi
    recorded_no_entry_reduction=false
    if [[ -f "$entry_reduction_marker" ]]; then
        recorded_no_entry_reduction=true
    fi
    if [[ "$recorded_no_entry_reduction" != "$no_entry_reduction" ]] &&
        [[ -n $(find "$out_dir" -mindepth 1 -maxdepth 1 ! -name '.disabled-inference.tmp.*' ! -name '.test-group-config' -print -quit) ]]; then
        echo "ERROR: --resume requires the recorded entry reduction setting or a fresh --out-dir" >&2
        exit 2
    fi
    if [[ "$recorded_inference" != "$disable_inference" ]] &&
        [[ -n $(find "$out_dir" -mindepth 1 -maxdepth 1 ! -name '.disabled-inference.tmp.*' ! -name '.test-group-config' -print -quit) ]]; then
        echo "ERROR: --resume requires the recorded --disable-inference list or a fresh --out-dir" >&2
        exit 2
    fi
fi

mapfile -d '' bins < <(find "$bin_dir" -type f -perm /111 -print0 | sort -z)
if ((${#bins[@]} == 0)); then
    echo "No executable files found in $bin_dir"
    exit 1
fi

group_config="$out_dir/.test-group-config"
if [[ -n "$group_bin" && -z "$group_pattern" || -z "$group_bin" && -n "$group_pattern" ]]; then
    echo "ERROR: --test-group-bin and --test-group must be supplied together" >&2
    exit 2
fi
if [[ -n "$group_repeat" ]] && [[ -z "$group_bin" || ! "$group_repeat" =~ ^[1-9][0-9]*$ ]]; then
    echo "ERROR: --test-repeat requires test group options and a positive integer" >&2
    exit 2
fi
case "$feature" in
    ""|full|nosched|random|mu) ;;
    *) echo "ERROR: unknown --feature: $feature" >&2; exit 2 ;;
esac
if [[ -n "$seed" && "$feature" != "random" ]]; then
    echo "ERROR: --seed requires --feature random" >&2
    exit 2
fi
if [[ -n "$test_filter" && ( -n "$group_bin" || -n "$group_pattern" ) ]]; then
    echo "ERROR: --test-filter cannot be combined with --test-group" >&2
    exit 2
fi
group_repeat=${group_repeat:-1}
feature_args=()
if [[ -n "$feature" ]]; then
    feature_args=(--feature "$feature")
fi
seed_args=()
if [[ -n "$seed" ]]; then
    seed_args=(--seed "$seed")
fi
filter_args=()
if [[ -n "$test_filter" ]]; then
    filter_args=(--test-filter "$test_filter")
fi
if [[ -n "$group_bin" ]]; then
    found=false
    for bin in "${bins[@]}"; do
        if [[ "${bin#"$bin_dir"/}" == "$group_bin" ]]; then
            found=true
            break
        fi
    done
    if ! $found; then
        echo "ERROR: --test-group-bin did not match an executable in --bin-dir: $group_bin" >&2
        exit 2
    fi
    printf -v config 'bin_dir=%q\nbinary=%q\npattern=%q\ngranularity=%q\ntimeout=%q\nfuzz_time=%q\nrecover_timeout=%q' \
        "$bin_dir" "$group_bin" "$group_pattern" "$granularity" "$timeout_seconds" "$fuzz_time_seconds" "$recover_timeout_seconds"
    if [[ "$group_repeat" != 1 ]]; then
        printf -v config '%s\nrepeat=%q' "$config" "$group_repeat"
    fi
    if [[ -f "$group_config" ]]; then
        if ! $resume || [[ $(cat -- "$group_config") != "$config" ]]; then
            echo "ERROR: use --resume with the recorded test group configuration or choose a fresh --out-dir" >&2
            exit 2
        fi
    elif [[ -n $(find "$out_dir" -mindepth 1 -maxdepth 1 -print -quit) ]]; then
        echo "ERROR: grouped runs require a fresh --out-dir" >&2
        exit 2
    else
        printf '%s\n' "$config" >"$group_config"
    fi
    printf 'Test group: %s %q repeat=%s\n' "$group_bin" "$group_pattern" "$group_repeat"
elif [[ -f "$group_config" ]]; then
    echo "ERROR: this result directory requires its recorded test group options" >&2
    exit 2
fi

echo "Disabled inference: ${disable_inference:-(none)}"
entry_args=()
if $no_entry_reduction; then
    entry_args=(--no-entry-reduction)
fi
coverage_required=false
if [[ "$feature" != "mu" && "$feature" != "nosched" ]]; then
    coverage_required=true
fi
if $coverage_required; then
    echo "SSA mode: $ssa_mode, Timeout policy: $timeout_policy"
    policy_file="$out_dir/.entry-policy"
    policy="v2 $timeout_policy $ssa_mode"
    if [[ "$ssa_mode" != off ]]; then
        policy+=" direct-memory-v2"
        digest=$(sha256sum < "$ssa_file") || digest=missing
        policy+=" $digest"
        # Include binary identities before trusting even a PROJECT_COMPLETE marker.
        policy+=" $(sha256sum -- "${bins[@]}" | sha256sum)"
    fi
    if $resume && [[ -e "$policy_file" || -e "$out_dir/PROJECT_COMPLETE" || -d "$done_dir" ]]; then
        if [[ ! -f "$policy_file" || $(cat -- "$policy_file") != "$policy" ]]; then
            echo "ERROR: --resume requires the same entry policy and SSA build or a fresh --out-dir" >&2
            exit 2
        fi
    fi
    printf '%s\n' "$policy" > "$policy_file"
fi
if $resume && [[ -f "$out_dir/PROJECT_COMPLETE" ]] &&
    { ! $coverage_required || grep -qx 'first_dispatch_checked: true' "$out_dir/PROJECT_COMPLETE"; }; then
    echo "Already complete: $out_dir/PROJECT_COMPLETE"
    echo "All ${#bins[@]} binaries were processed in a previous run; drop PROJECT_COMPLETE to force a re-run."
    exit 0
fi

if ! $resume; then
    rm -rf -- "$done_dir"
    rm -f -- "$out_dir/allpanic.txt" "$out_dir/alldatarace.txt" "$out_dir/PROJECT_COMPLETE"
elif $coverage_required; then
    # A marker produced before first-dispatch completion only covers the
    # ranked search. Retire it before resuming under the new criteria.
    rm -f -- "$out_dir/PROJECT_COMPLETE"
fi
if $no_entry_reduction; then
    touch -- "$entry_reduction_marker"
elif ! $resume; then
    rm -f -- "$entry_reduction_marker"
fi
if ! $resume || [[ ! -f "$inference_config" ]]; then
    config_tmp=$(mktemp -- "$inference_config.tmp.XXXXXX")
    printf '%s\n' "$disable_inference" >"$config_tmp"
    mv -f -- "$config_tmp" "$inference_config"
fi
mkdir -p -- "$done_dir"

echo "BinDir: $bin_dir"
echo "OutDir: $out_dir"
echo "Granularity: $granularity, Timeout: ${timeout_seconds}s, FuzzTime: ${fuzz_time_seconds}s, RecoverTimeout: ${recover_timeout_seconds}s, Feature: ${feature:-full}, Filter: ${test_filter:-all}"
echo "Resume: $resume"
echo "Found ${#bins[@]} binaries"
echo

project_start=$(date +%s)
ok=0
failed=0
skipped=0
resume_args=()
if $resume; then
    resume_args=(--resume)
fi

for bin in "${bins[@]}"; do
    relative=${bin#"$bin_dir"/}
    safe_name=${relative//\//__}
    out_file="$out_dir/${safe_name}.txt"

    if $resume && [[ -f "$done_dir/$safe_name" ]] &&
        { ! $coverage_required || {
            grep -q ' rc=0$' "$done_dir/$safe_name" &&
            grep -qx 'first_dispatch_checked: true' "$done_dir/$safe_name"
        }; }; then
        skipped=$((skipped + 1))
        echo "[$((ok + failed + skipped))/${#bins[@]}] SKIP (done) $relative"
        continue
    fi

    index=$((ok + failed + skipped + 1))
    echo "[$index/${#bins[@]}] $relative -> $out_file"

    rc=0
    group_args=()
    if [[ "$relative" == "$group_bin" ]]; then
        group_args=(--test-group "$group_pattern" --test-repeat "$group_repeat")
    fi
    if ! $resume || ! $coverage_required; then
        : >"$out_file"
    else
        printf '\n[RUN_FULL_RESUME] %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" >>"$out_file"
    fi
    "$fuzz_bin" \
        --task full \
        --path "$bin" \
        --granularity "$granularity" \
        --timeout "$timeout_seconds" \
        --fuzztime "$fuzz_time_seconds" \
        --recovertimeout "$recover_timeout_seconds" \
        "${feature_args[@]}" \
        "${inference_args[@]}" \
        "${entry_args[@]}" \
        "${policy_args[@]}" \
        "${seed_args[@]}" \
        "${filter_args[@]}" \
        "${group_args[@]}" \
        "${resume_args[@]}" \
        --outdir "$out_dir" >>"$out_file" 2>&1 || rc=$?
    if ((rc == 0)); then
        ok=$((ok + 1))
    else
        failed=$((failed + 1))
        echo "  WARNING: exit code $rc"
    fi
    if ((rc == 0)) || ! $coverage_required; then
        date '+%Y-%m-%d %H:%M:%S rc='"$rc" >"$done_dir/$safe_name"
        if $coverage_required; then
            printf 'first_dispatch_checked: true\n' >>"$done_dir/$safe_name"
        fi
    fi
done

elapsed=$(( $(date +%s) - project_start ))
elapsed_text=$(printf '%d.%02d:%02d:%02d' "$((elapsed / 86400))" "$((elapsed / 3600 % 24))" "$((elapsed / 60 % 60))" "$((elapsed % 60))")
race_file="$out_dir/alldatarace.txt"
if ((failed == 0)) || ! $coverage_required; then
    printf 'completed: %s\nbin_dir: %s\nout_dir: %s\ngranularity: %s\nbinaries: %s\nok: %s\nfailed: %s\nresumed_skipped: %s\nelapsed: %s\nfirst_dispatch_checked: %s\n' \
        "$(date '+%Y-%m-%d %H:%M:%S')" "$bin_dir" "$out_dir" "$granularity" "${#bins[@]}" "$ok" "$failed" "$skipped" "$elapsed_text" "$coverage_required" >"$out_dir/PROJECT_COMPLETE"
fi

echo
echo "Done: $ok ok, $failed failed, $skipped resumed, ${#bins[@]} total"
echo "Aggregated reports: $out_dir/allpanic.txt / $race_file"
if ((failed == 0)) || ! $coverage_required; then
    echo "Completion marker: $out_dir/PROJECT_COMPLETE"
fi
echo "Project total elapsed: $elapsed_text"

((failed == 0))
