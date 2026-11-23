#!/usr/bin/env python3
"""Run one package's adaptive race baseline under a shared wall-clock deadline."""
import argparse
import json
import math
import os
import signal
import subprocess
import time
from collections import Counter
from pathlib import Path

from decode_test_json import TIMEOUT_MARK, blocks, events
from race_digest import panic_signature, signature


def run_batch(pkg, count, deadline, log):
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        return None, True
    cmd = ["go", "test", "-race", "-json", "-failfast=false", "-count", str(count),
           "-timeout", f"{math.ceil(remaining)}s", pkg]
    with subprocess.Popen(cmd, stdout=log, stderr=subprocess.STDOUT,
                          start_new_session=True) as proc:
        try:
            return proc.wait(timeout=max(0, deadline - time.monotonic())), False
        except (subprocess.TimeoutExpired, KeyboardInterrupt) as err:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            proc.wait()
            if isinstance(err, KeyboardInterrupt):
                raise
            return proc.returncode, True


def batch_rounds(path, offset, count, panicked):
    starts = Counter()
    final = False
    build_failed = False
    for event in events(path, offset):
        name = event.get("Test", "")
        if name and "/" not in name and event.get("Action") == "run":
            starts[name] += 1
        if not name and event.get("Output", "").strip() in ("PASS", "FAIL"):
            final = True
        if event.get("Action") == "build-fail" or event.get("FailedBuild"):
            build_failed = True

    tests = [n for name, n in starts.items() if name.startswith("Test")]
    fuzz = [n for name, n in starts.items() if name.startswith("Fuzz")]
    examples = any(name.startswith("Example") for name in starts)
    repeated = tests or fuzz
    normal_end = final and not panicked
    if not repeated:
        return int(normal_end and examples), examples, normal_end, build_failed

    # Go finishes a Test round before starting the next one, including parallel
    # tests. On abort the last observed round may only have started.
    if normal_end or (tests and (fuzz or examples)) or (not tests and examples):
        completed = min(repeated)
    else:
        completed = max(repeated) - 1
    return min(count, completed), False, normal_end, build_failed


def run_package(args):
    start = time.monotonic()
    deadline = start + args.timeout_minutes * 60
    initial = args.count
    target = initial
    completed = 0
    base_hits = 0
    extra_hits = 0
    seen = set()
    example_only = False
    failed = False
    stop = "target_reached"
    args.log.write_bytes(b"")
    while completed < target:
        base_phase = completed < initial
        batch_count = (initial if base_phase else target) - completed
        if args.max_batch > 0:
            batch_count = min(batch_count, args.max_batch)
        if example_only:
            batch_count = 1
        offset = args.log.stat().st_size
        with args.log.open("ab", buffering=0) as output:
            rc, wall_timeout = run_batch(args.package, batch_count, deadline, output)
            if rc is not None:
                output.write(b"\n")
        if rc is None:
            stop = "timeout"
            break
        failed |= rc != 0

        defects = set()
        for _, lines in blocks(args.log, "race", offset):
            key = signature(lines, args.marker, external_sites=True)
            if key is not None:
                defects.add(("race", key))
        panics = blocks(args.log, "panic", offset)
        go_timeout = any(lines[0].startswith(TIMEOUT_MARK) for _, lines in panics)
        for _, lines in panics:
            if not lines[0].startswith(TIMEOUT_MARK):
                defects.add(("panic", panic_signature(lines, args.marker)))
        new = len(defects - seen)
        seen.update(defects)
        target += new * args.extension
        if base_phase:
            base_hits += new
        else:
            extra_hits += new

        finished, example_only, normal_end, build_failed = batch_rounds(
            args.log, offset, batch_count, bool(panics))
        completed += finished
        if wall_timeout or go_timeout:
            stop = "timeout"
            break
        if build_failed:
            stop = "build_error"
            break
        if not normal_end and not defects and not panics:
            stop = "early_exit"
            break
        if normal_end and not finished:
            stop = "no_tests"
            break

    return {
        "package": args.package,
        "log": args.log.name,
        "base_target": initial,
        "extension": args.extension,
        "timeout_minutes": args.timeout_minutes,
        "max_batch": args.max_batch,
        "completed": completed,
        "target": target,
        "base_new_defects": base_hits,
        "extra_new_defects": extra_hits,
        "stop_reason": stop,
        "elapsed_s": round(time.monotonic() - start, 3),
        "failed": failed or stop != "target_reached" or bool(seen),
    }


def terminate(_signum, _frame):
    raise KeyboardInterrupt


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("package")
    ap.add_argument("marker")
    ap.add_argument("log", type=Path)
    ap.add_argument("rounds_file", type=Path)
    ap.add_argument("--count", type=int, required=True)
    ap.add_argument("--extension", type=int, required=True)
    ap.add_argument("--timeout-minutes", type=int, required=True)
    ap.add_argument("--max-batch", type=int, default=0)
    args = ap.parse_args()
    if args.max_batch < 0:
        ap.error("--max-batch must be >= 0")
    signal.signal(signal.SIGTERM, terminate)
    try:
        result = run_package(args)
    except KeyboardInterrupt:
        return 130
    with args.rounds_file.open("a", encoding="utf-8") as fh:
        fh.write(json.dumps(result, ensure_ascii=False) + "\n")
    print("rounds={completed}/{target}, new defects={base_new_defects}+{extra_new_defects}, "
          "stop={stop_reason}".format(**result))
    return int(result["failed"])


if __name__ == "__main__":
    raise SystemExit(main())
