#!/usr/bin/env python3
"""Summarize GoPie ordinary entry-pair coverage from per-binary logs."""

import argparse
from collections import defaultdict
import gzip
import json
from pathlib import Path
import re
import sys


BEGIN = "[PAIR_COVERAGE_BEGIN] "
RESULT = "[PAIR_COVERAGE] "
EXEC = re.compile(r'^\[FUZZER_EXEC_SUMMARY\] session=(\d+) test=("(?:[^"\\]|\\.)*") ')
COUNTS = ("generated", "dispatched", "hit", "unknown_feedback")
SESSION_COUNTS = ("preexec_overlap_pairs", "search_overlap_pairs", "unattributed_dispatched")


def read_log(path):
    open_log = gzip.open if path.suffix == ".gz" else open
    pending, complete, incomplete = {}, [], []
    execution_summaries, reported_ids = {}, set()
    with open_log(path, "rt", encoding="utf-8", errors="replace") as stream:
        for line_number, line in enumerate(stream, 1):
            prefix, _, payload = line.partition(" ")
            if prefix + " " in (BEGIN, RESULT):
                try:
                    row = json.loads(payload)
                    key = tuple(row[field] for field in ("session", "binary", "test", "granularity"))
                except (ValueError, KeyError, TypeError):
                    incomplete.append({"line": line_number, "reason": "invalid_summary_record"})
                    continue
                reported_ids.add((row["session"], row["test"]))
                row.update(line=line_number)
                if prefix + " " == BEGIN:
                    if key in pending:
                        incomplete.append(dict(pending[key], reason="missing_coverage_summary"))
                    pending[key] = row
                else:
                    pending.pop(key, None)
                    complete.append(row)
            elif match := EXEC.match(line):
                try:
                    key = (int(match[1]), json.loads(match[2]))
                except ValueError:
                    incomplete.append({"line": line_number, "reason": "invalid_execution_summary"})
                    continue
                execution_summaries[key] = line_number
    for row in pending.values():
        incomplete.append(dict(row, reason="missing_coverage_summary"))
    for (session, test), line_number in execution_summaries.items():
        if (session, test) not in reported_ids:
            incomplete.append({"line": line_number, "session": session, "test": test, "reason": "coverage_unavailable"})
    return complete, incomplete


def report_row(rule, anchor, counts):
    generated, dispatched, hit = (counts[field] for field in COUNTS[:3])
    return dict(counts, rule=rule, anchor=anchor, not_dispatched=generated - dispatched,
                hit_per_generated=hit / generated if generated else None,
                hit_per_dispatched=hit / dispatched if dispatched else None)


def build_report(paths, project, round_label):
    sessions, incomplete = [], []
    project_rows = defaultdict(lambda: defaultdict(lambda: dict.fromkeys(COUNTS, 0)))
    project_counts = defaultdict(lambda: dict.fromkeys(SESSION_COUNTS, 0))
    identities = {}
    for path in paths:
        complete, missing = read_log(path)
        for row in missing:
            incomplete.append(dict(row, log=str(path)))
        for session in complete:
            mode = session["granularity"]
            identity = session.get("pair_identity", "legacy")
            if identities.setdefault(mode, identity) != identity:
                raise ValueError(f"{mode}: cannot combine legacy and site-based pair counts ({path})")
            sessions.append(dict(session, log=str(path)))
            for field in SESSION_COUNTS:
                project_counts[mode][field] += session[field]
            for row in session["rows"]:
                totals = project_rows[mode][row["rule"], row["anchor"]]
                for field in COUNTS:
                    totals[field] += row[field]
    totals = {}
    for mode, rows in sorted(project_rows.items()):
        totals[mode] = dict(project_counts[mode], pair_identity=identities[mode],
                            rows=[report_row(rule, anchor, counts)
                                  for (rule, anchor), counts in sorted(rows.items())])
    return {"project": project, "round": round_label, "totals": totals, "sessions": sessions,
            "incomplete_sessions": incomplete}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("logs", nargs="+", type=Path, help="log files or result directories")
    parser.add_argument("--project", required=True)
    parser.add_argument("--round", required=True, dest="round_label")
    opts = parser.parse_args()
    paths = set()
    for source in opts.logs:
        if source.is_file():
            paths.add(source.resolve())
        elif source.is_dir():
            for pattern in ("*.txt", "*.txt.gz", "*.log", "*.log.gz"):
                paths.update(path.resolve() for path in source.glob(pattern) if path.is_file())
        else:
            parser.error(f"path does not exist: {source}")
    if not paths:
        parser.error("no logs found")
    try:
        report = build_report(sorted(paths), opts.project, opts.round_label)
    except ValueError as error:
        parser.error(str(error))
    json.dump(report, sys.stdout, ensure_ascii=False, indent=2)
    print()


if __name__ == "__main__":
    main()
