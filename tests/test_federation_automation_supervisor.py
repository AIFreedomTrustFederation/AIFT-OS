"""Real child-process fault injection, offline and without App credentials."""
import json
import sys
import time
import unittest

from federation_automation.supervisor import (
    WorkerDeadlineExceeded, WorkerLeaseLost, WorkerProcessFailed, run_process,
)


def command(code):
    return [sys.executable, "-c", code]


class SupervisorTests(unittest.TestCase):
    def test_success_requires_real_child_result(self):
        outcome = run_process(command(
            "import json,sys; print(json.dumps(json.load(sys.stdin)))"),
            {"ok": True}, lambda: True, timeout=5, heartbeat=0.1)
        self.assertEqual(outcome, {"ok": True})

    def test_hung_child_is_terminated_despite_valid_heartbeat(self):
        calls = []
        started = time.monotonic()
        with self.assertRaises(WorkerDeadlineExceeded):
            run_process(command("import time; time.sleep(30)"), {},
                        lambda: calls.append(True) or True, timeout=0.6, heartbeat=0.1)
        self.assertGreater(len(calls), 1)
        self.assertLess(time.monotonic() - started, 6)

    def test_lost_lease_terminates_child(self):
        calls = []
        with self.assertRaises(WorkerLeaseLost):
            run_process(command("import time; time.sleep(30)"), {},
                        lambda: calls.append(True) or len(calls) == 1,
                        timeout=5, heartbeat=0.1)

    def test_nonzero_exit_and_invalid_json_fail_closed(self):
        for code in ("raise SystemExit(9)", "print('not a receipt')", "print('[]')"):
            with self.subTest(code=code), self.assertRaises(WorkerProcessFailed):
                run_process(command(code), {}, lambda: True, timeout=5, heartbeat=0.1)

    def test_no_ownership_means_no_process(self):
        with self.assertRaises(WorkerLeaseLost):
            run_process(["not-a-real-executable"], {}, lambda: False)

    def test_invalid_deadline_rejected(self):
        for value in (0, -1, float("inf"), 1801):
            with self.assertRaises(ValueError):
                run_process([], {}, lambda: True, timeout=value)


if __name__ == "__main__":
    unittest.main()
