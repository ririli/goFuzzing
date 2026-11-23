"""Regression tests for the adaptive Go race baseline."""
import json
import os
import shlex
import sys
import tempfile
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
import race_adaptive


def runs(*names):
    return [{"Action": "run", "Test": name} for name in names]


def output(*lines):
    return [{"Action": "output", "Output": line + "\n"} for line in lines]


def race(first, second, address="0x01"):
    return output(
        "WARNING: DATA RACE",
        f"Write at {address} by goroutine 1:",
        f"    /src/project/main.go:{first} +0x2",
        "",
        f"Previous read at {address} by goroutine 2:",
        f"    /src/project/main.go:{second} +0x9",
        "==================",
    )


class AdaptiveRaceTest(unittest.TestCase):
    def simulate(self, batches, max_batch=0):
        requested = []
        deadline_seen = []
        remaining = iter(batches)

        def run_batch(pkg, count, deadline, log):
            self.assertEqual(pkg, "example.org/project")
            requested.append(count)
            deadline_seen.append(deadline)
            rc, timed_out, events = next(remaining)
            for event in events:
                log.write((json.dumps(event) + "\n").encode())
            return rc, timed_out

        with tempfile.TemporaryDirectory() as directory:
            args = SimpleNamespace(
                package="example.org/project", marker="project", count=3, extension=2,
                timeout_minutes=25, max_batch=max_batch, log=Path(directory) / "package.json",
            )
            with patch.object(race_adaptive, "run_batch", side_effect=run_batch):
                result = race_adaptive.run_package(args)
        self.assertIsNone(next(remaining, None))
        self.assertEqual(len(set(deadline_seen)), 1)
        return result, requested

    def test_base_and_extension_discoveries_share_one_target(self):
        result, requested = self.simulate([
            (1, False, runs("TestCase", "TestCase", "TestCase") + race(1, 2) + output("FAIL")),
            (1, False, runs("TestCase", "TestCase") + race(2, 1, "0xab") + race(1, 3) + output("FAIL")),
            (0, False, runs("TestCase", "TestCase") + output("PASS")),
        ])
        self.assertEqual(requested, [3, 2, 2])
        self.assertEqual((result["completed"], result["target"]), (7, 7))
        self.assertEqual((result["base_new_defects"], result["extra_new_defects"]), (1, 1))

    def test_panic_restarts_and_completed_rounds_are_kept(self):
        panic = output("panic: failure", "", "goroutine 12 [running]:",
                       "project.TestCase()", "    /src/project/main_test.go:10 +0x3")
        result, requested = self.simulate([
            (1, False, runs("TestCase", "TestOther", "TestCase") + panic),
            (1, False, runs("TestCase", "TestOther", "TestCase") + panic),
            (0, False, runs("TestCase", "TestOther") + output("PASS")),
            (0, False, runs("TestCase", "TestOther", "TestCase", "TestOther") + output("PASS")),
        ])
        self.assertEqual(requested, [3, 2, 1, 2])
        self.assertEqual((result["completed"], result["target"]), (5, 5))
        self.assertEqual(result["base_new_defects"], 1)

    def test_cutoff_keeps_previous_round_without_rewarding_timeout(self):
        result, requested = self.simulate([
            (1, False, runs("TestCase", "TestCase") + output("panic: test timed out after 25m0s"))
        ])
        self.assertEqual(requested, [3])
        self.assertEqual((result["completed"], result["target"]), (1, 3))
        self.assertEqual(result["stop_reason"], "timeout")

    def test_max_batch_splits_base_rounds(self):
        result, requested = self.simulate([
            (0, False, runs("TestCase", "TestCase") + output("PASS")),
            (0, False, runs("TestCase") + output("PASS")),
        ], max_batch=2)
        self.assertEqual(requested, [2, 1])
        self.assertEqual((result["completed"], result["target"]), (3, 3))
        self.assertEqual(result["max_batch"], 2)

    def test_build_failure_stops_without_retry(self):
        result, requested = self.simulate([(1, False, [{"Action": "build-fail"}])])
        self.assertEqual(requested, [3])
        self.assertEqual(result["completed"], 0)
        self.assertEqual(result["stop_reason"], "build_error")

    def test_wall_deadline_kills_the_test_process_group(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            go = root / "go"
            go.write_text(
                "#!/bin/sh\n(sleep 0.8; touch " + shlex.quote(str(root / "leaked")) + ") &\n"
                "echo started\nwait\n",
                encoding="utf-8",
            )
            go.chmod(0o755)
            with patch.dict(os.environ, PATH=f"{root}:{os.environ['PATH']}"):
                with (root / "log").open("wb") as log:
                    rc, timed_out = race_adaptive.run_batch(
                        "example.org/project", 3, time.monotonic() + 0.2, log)
            self.assertTrue(timed_out)
            self.assertLess(rc, 0)
            self.assertEqual((root / "log").read_bytes(), b"started\n")
            time.sleep(0.8)
            self.assertFalse((root / "leaked").exists())


if __name__ == "__main__":
    unittest.main()
