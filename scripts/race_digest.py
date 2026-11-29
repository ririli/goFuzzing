#!/usr/bin/env python3
"""Render a race-baseline result dir into a human-readable REPORT.md.

Reads package_logs/*.json (go test -json), deduplicates data races by the pair
of project-code access sites, separates real panics from the `test timed out`
abortions caused by the per-package gate, and lists packages that did not
finish all --count rounds.

Usage:
  python3 race_digest.py RESULT_DIR PROJECT_MARKER
"""
import argparse
import json
import os
import re
import sys
from collections import Counter

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from decode_test_json import TIMEOUT_MARK, blocks  # noqa: E402

ACCESS = re.compile(r"^\s*(Read|Write|Previous read|Previous write) at (0x[0-9a-f]+) by goroutine (\d+)")
FRAME = re.compile(r"^\s+(\S+\.go:\d+)")
NOISE = ("/runtime/", "testing.go", "toolchain", "/reflect/")


def signature(lines, marker, *, external_sites=False):
    """(site_a, site_b) of the two racing accesses, in project code."""
    sides = []
    frames = None
    for ln in lines:
        if ACCESS.match(ln):
            if frames is not None:
                sides.append(access_site(frames, marker, external_sites))
            frames = []
            continue
        if frames is None:
            continue
        if not ln.strip() or ln.startswith("Goroutine "):
            sides.append(access_site(frames, marker, external_sites))
            frames = None
        else:
            frames.append(ln)
    if frames is not None:
        sides.append(access_site(frames, marker, external_sites))
    if external_sites and (len(sides) < 2 or None in sides[:2]):
        return None
    sites = [site for site in sides[:2] if site]
    sites.extend(["<second-site-outside-project>"] * (2 - len(sites)))
    return tuple(sorted(sites))


def access_site(lines, marker, external_sites):
    fallback = None
    for line in lines:
        frame = FRAME.match(line)
        if frame:
            site = frame.group(1)
            if any(noise in site for noise in NOISE):
                continue
            if marker in site:
                return site
            if external_sites and fallback is None:
                fallback = site
    return fallback


def panic_signature(lines, marker):
    """Deduplicate by the message and the first project frame in the crashing stack."""
    message = re.sub(r"\b0x[0-9a-fA-F]+\b", "<addr>", lines[0])
    message = re.sub(r"/tmp/go-build\d+", "<tmp>", message)
    stack = []
    for line in lines[1:]:
        if line.strip():
            stack.append(line)
        elif stack:
            break
    return (message, access_site(stack, marker, external_sites=True))


def log_stem(name):
    if name.endswith(".json.gz"):
        return name[:-8]
    if name.endswith(".json"):
        return name[:-5]
    return name


def summary_head(res_dir):
    rows, stats = [], []
    with open(os.path.join(res_dir, "summary.txt"), errors="replace") as fh:
        for ln in fh:
            if ln.startswith("  ") and ":" in ln:
                k, v = ln.split(":", 1)
                stats.append("%-18s %s" % (k.strip(), v.strip()))
            elif ln.lstrip().startswith("Package"):
                continue
            elif ln.strip() and not ln.startswith(" ") and set(ln.strip()) != {"="}:
                p = ln.split()
                if len(p) == 5 and p[1] in ("PASS", "FAIL"):
                    rows.append(p)
    return stats, rows


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("res_dir")
    ap.add_argument("marker", help="substring identifying project frames, e.g. fabio")
    args = ap.parse_args()

    stats, rows = summary_head(args.res_dir)
    logs = os.path.join(args.res_dir, "package_logs")
    rounds_path = os.path.join(args.res_dir, "adaptive_rounds.jsonl")
    adaptive = any(line.startswith("Extend per defect ") for line in stats)
    round_rows = []
    if adaptive:
        with open(rounds_path, encoding="utf-8") as fh:
            round_rows = [json.loads(line) for line in fh]
    groups = {}
    real_panics = []
    adaptive_panics = {}
    race_warnings = 0
    fake_timeout = Counter()
    available = {}
    for name in sorted(os.listdir(logs)):
        if name.endswith(".json") or name.endswith(".json.gz"):
            available.setdefault(log_stem(name) + ".json", name)
    if adaptive:
        names = [available[row["log"]] for row in round_rows if row["log"] in available]
        packages = {available[row["log"]]: row["package"]
                    for row in round_rows if row["log"] in available}
    else:
        names = sorted(available.values())
        packages = {}
    for name in names:
        pkg = packages[name] if adaptive else log_stem(name).split("__", 1)[-1]
        path = os.path.join(logs, name)
        for test, lines in blocks(path, "race"):
            race_warnings += 1
            key = signature(lines, args.marker, external_sites=adaptive)
            if key is None:
                continue
            g = groups.setdefault(key, {"n": 0, "pkg": pkg, "test": test, "lines": lines})
            g["n"] += 1
        for test, lines in blocks(path, "panic"):
            if lines[0].startswith(TIMEOUT_MARK):
                fake_timeout[pkg] += 1
                continue
            item = {"head": "%s  [%s]" % (test or "-", pkg), "body": lines[:14]}
            if adaptive:
                adaptive_panics.setdefault(panic_signature(lines, args.marker), item)
            else:
                real_panics.append(item)
    if adaptive:
        real_panics = list(adaptive_panics.values())

    out = ["# race 基线可读报告 — %s" % os.path.basename(args.res_dir), ""]
    out += ["```"] + stats + ["```", ""]
    out += ["- 去重后数据竞争对数: **%d**（原始 WARNING 块 %d）"
            % (len(groups), race_warnings)]
    panic_label = "去重后真实 panic" if adaptive else "真实 panic 条目"
    out += ["- %s: **%d**；Go 测试框架超时 panic: **%d**"
            % (panic_label, len(real_panics), sum(fake_timeout.values()))]
    if fake_timeout and not adaptive:
        out += ["  - 出现 Go 测试框架超时的包（核查实际轮次）: %s" % ", ".join(sorted(fake_timeout))]
    out += [""]

    def render(title, items, limit=12):
        out.append("## %s (%d)\n" % (title, len(items)))
        for i, it in enumerate(items[:limit]):
            out.append("### %d. %s" % (i + 1, it["head"]))
            out.extend(["```"] + it["body"] + ["```", ""])
        if len(items) > limit:
            out.append("_另有 %d 条未展开_\n" % (len(items) - limit))

    race_items = [{"head": "%s <-> %s  ×%d  [%s]  test=%s"
                          % (k[0], k[1], v["n"], v["pkg"], v["test"] or "-"),
                   "body": v["lines"][:26]}
                  for k, v in sorted(groups.items(), key=lambda x: -x[1]["n"])]
    render("数据竞争（按访问点对去重）", race_items)
    render("真实 panic", real_panics)

    if adaptive:
        base_hits = sum(row["base_new_defects"] for row in round_rows)
        extra_hits = sum(row["extra_new_defects"] for row in round_rows)
        incomplete = sum(row["completed"] < row["target"] for row in round_rows)
        out += ["## 自适应轮次", "",
                "- 各包内去重后，基础阶段检出 **%d** 个，追加阶段新检出 **%d** 个。" % (base_hits, extra_hits),
                "- **%d** 个包未达到最终目标轮次。" % incomplete, "",
                "| 包 | 已完成 / 最终目标 | 基础阶段新缺陷 | 追加阶段新缺陷 | 停止原因 |",
                "|---|---:|---:|---:|---|"]
        out += ["| {package} | {completed}/{target} | {base_new_defects} | {extra_new_defects} | {stop_reason} |"
                .format(**row) for row in round_rows]
        out += [""]

    dirty = [r for r in rows if r[1] == "FAIL" or r[2] != "0" or r[3] != "0"]
    out += ["## 非干净包 (%d)\n" % len(dirty),
            "| Package | Result | Races | Panics | Seconds |", "|---|---|---|---|---|"]
    out += ["| %s | %s | %s | %s | %s |" % tuple(r) for r in dirty]

    dst = os.path.join(args.res_dir, "REPORT.md")
    with open(dst, "w") as fh:
        fh.write("\n".join(out) + "\n")
    print("wrote %s (%d bytes)" % (dst, os.path.getsize(dst)))


if __name__ == "__main__":
    main()
