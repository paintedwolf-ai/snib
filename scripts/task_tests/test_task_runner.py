#!/usr/bin/env python3
"""Bounded behavioral fixtures for ./task and the snib admission scheduler."""

from __future__ import annotations

import fcntl
import json
import os
from pathlib import Path
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
import unittest

REPO_ROOT = Path(__file__).resolve().parents[2]
SCRIPTS_DIR = REPO_ROOT / "scripts"
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import snib_scheduler as sched


def _make_executable(path: Path, content: str) -> None:
    path.write_text(content, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)


def _stage_checkout(base: Path, name: str) -> Path:
    """Create an isolated minimal checkout copy containing ./task and scripts/."""
    dest = base / name
    dest.mkdir(parents=True, exist_ok=True)
    shutil.copy2(REPO_ROOT / "task", dest / "task")
    (dest / "scripts").mkdir(exist_ok=True)
    shutil.copy2(REPO_ROOT / "scripts" / "task.py", dest / "scripts" / "task.py")
    shutil.copy2(REPO_ROOT / "scripts" / "snib_scheduler.py", dest / "scripts" / "snib_scheduler.py")
    return dest


def _stage_fake_go_bin(base: Path, name: str, script_body: str) -> Path:
    bin_dir = base / name
    bin_dir.mkdir(parents=True, exist_ok=True)
    _make_executable(bin_dir / "go", "#!/usr/bin/env sh\n" + script_body + "\n")
    return bin_dir


def _status(checkout: Path, env: dict[str, str]) -> dict:
    proc = subprocess.run(
        [str(checkout / "task"), "test:status"],
        cwd=str(checkout),
        env=env,
        capture_output=True,
        text=True,
        timeout=15,
        check=True,
    )
    return json.loads(proc.stdout)


def _wait_for(predicate, timeout: float = 15.0, interval: float = 0.1):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        last = predicate()
        if last:
            return last
        time.sleep(interval)
    raise AssertionError(f"condition not met within {timeout}s (last={last!r})")


class SnibTaskSchedulerBehaviorTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="snib-task-test-"))
        self.state_dir = self.tmp / "state"
        self.checkout_a = _stage_checkout(self.tmp, "checkout-a")
        self.checkout_b = _stage_checkout(self.tmp, "checkout-b")
        self.checkout_c = _stage_checkout(self.tmp, "checkout-c")

    def tearDown(self) -> None:
        shutil.rmtree(self.tmp, ignore_errors=True)

    def _base_env(self, extra_bin: Path | None = None, capacity: int = 1) -> dict[str, str]:
        env = dict(os.environ)
        env["SNIB_TASK_STATE_DIR"] = str(self.state_dir)
        env["SNIB_TASK_CAPACITY"] = str(capacity)
        env["SNIB_TASK_HOST"] = "shared"
        if extra_bin is not None:
            env["PATH"] = f"{extra_bin}{os.pathsep}{env.get('PATH', '')}"
        return env

    def test_two_checkouts_contend_and_proceed_after_release(self) -> None:
        started_a = self.tmp / "a.started"
        release_a = self.tmp / "a.release"
        bin_a = _stage_fake_go_bin(
            self.tmp,
            "bin-a",
            f'touch "{started_a}"\nwhile [ ! -f "{release_a}" ]; do sleep 0.05; done\nexit 0',
        )
        bin_b = _stage_fake_go_bin(self.tmp, "bin-b", "exit 0")

        env_a = self._base_env(bin_a, capacity=1)
        env_b = self._base_env(bin_b, capacity=1)

        proc_a = subprocess.Popen(
            [str(self.checkout_a / "task"), "go:vet"],
            cwd=str(self.checkout_a),
            env=env_a,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        try:
            _wait_for(lambda: started_a.exists())
            proc_b = subprocess.Popen(
                [str(self.checkout_b / "task"), "go:vet"],
                cwd=str(self.checkout_b),
                env=env_b,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            try:
                def both_visible():
                    st_a = _status(self.checkout_a, env_a)
                    st_b = _status(self.checkout_b, env_b)
                    if len(st_a["active"]) == 1 and len(st_a["waiting"]) == 1 and st_a["active"] == st_b["active"]:
                        return st_b
                    return None

                st = _wait_for(both_visible)
                self.assertEqual(st["active"][0]["checkout"], str(self.checkout_a.resolve()))
                self.assertEqual(st["waiting"][0]["checkout"], str(self.checkout_b.resolve()))
                self.assertEqual(st["waiting"][0]["blocker"]["kind"], "workers")

                release_a.write_text("go\n", encoding="utf-8")
                self.assertEqual(proc_a.wait(timeout=15), 0)
                self.assertEqual(proc_b.wait(timeout=15), 0)

                final_st = _status(self.checkout_a, env_a)
                self.assertEqual(final_st["active"], [])
                self.assertEqual(final_st["waiting"], [])
                states = {r["checkout"]: r["state"] for r in final_st["recent_receipts"]}
                self.assertEqual(states[str(self.checkout_a.resolve())], "passed")
                self.assertEqual(states[str(self.checkout_b.resolve())], "passed")
            finally:
                if proc_b.poll() is None:
                    proc_b.kill()
                    proc_b.wait(timeout=5)
        finally:
            release_a.touch(exist_ok=True)
            if proc_a.poll() is None:
                proc_a.kill()
                proc_a.wait(timeout=5)

    def test_waiting_work_proceeds_after_interruption(self) -> None:
        started_a = self.tmp / "int-a.started"
        bin_a = _stage_fake_go_bin(self.tmp, "bin-int-a", f'touch "{started_a}"\nsleep 60')
        bin_b = _stage_fake_go_bin(self.tmp, "bin-int-b", "exit 0")

        env_a = self._base_env(bin_a, capacity=1)
        env_b = self._base_env(bin_b, capacity=1)

        proc_a = subprocess.Popen(
            [str(self.checkout_a / "task"), "go:vet"],
            cwd=str(self.checkout_a),
            env=env_a,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        try:
            _wait_for(lambda: started_a.exists())
            proc_b = subprocess.Popen(
                [str(self.checkout_b / "task"), "go:vet"],
                cwd=str(self.checkout_b),
                env=env_b,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            try:
                _wait_for(lambda: len(_status(self.checkout_a, env_a)["waiting"]) == 1)
                proc_a.send_signal(signal.SIGINT)
                self.assertNotEqual(proc_a.wait(timeout=15), 0)
                self.assertEqual(proc_b.wait(timeout=15), 0)
            finally:
                if proc_b.poll() is None:
                    proc_b.kill()
                    proc_b.wait(timeout=5)
        finally:
            if proc_a.poll() is None:
                proc_a.kill()
                proc_a.wait(timeout=5)

    def test_cancellation_targets_only_intended_ticket(self) -> None:
        started_a = self.tmp / "cancel-a.started"
        release_a = self.tmp / "cancel-a.release"
        started_b = self.tmp / "cancel-b.started"
        bin_a = _stage_fake_go_bin(self.tmp, "bin-cancel-a", "exit 0")
        bin_b = _stage_fake_go_bin(self.tmp, "bin-cancel-b", "exit 0")
        bin_c = _stage_fake_go_bin(self.tmp, "bin-cancel-c", "exit 0")

        _make_executable(
            bin_a / "gofmt",
            f'#!/usr/bin/env sh\ntouch "{started_a}"\nwhile [ ! -f "{release_a}" ]; do sleep 0.05; done\nexit 0\n',
        )
        _make_executable(
            bin_b / "gofmt",
            f'#!/usr/bin/env sh\ntouch "{started_b}"\nsleep 60\n',
        )
        _make_executable(bin_c / "gofmt", "#!/usr/bin/env sh\nexit 0\n")

        env_a = self._base_env(bin_a, capacity=2)
        env_b = self._base_env(bin_b, capacity=2)
        env_c = self._base_env(bin_c, capacity=2)

        proc_a = subprocess.Popen(
            [str(self.checkout_a / "task"), "go:fmt"],
            cwd=str(self.checkout_a),
            env=env_a,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        proc_b = None
        proc_c = None
        try:
            _wait_for(lambda: started_a.exists())
            proc_b = subprocess.Popen(
                [str(self.checkout_b / "task"), "go:fmt"],
                cwd=str(self.checkout_b),
                env=env_b,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            _wait_for(lambda: started_b.exists())
            proc_c = subprocess.Popen(
                [str(self.checkout_c / "task"), "go:fmt"],
                cwd=str(self.checkout_c),
                env=env_c,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )

            def two_active_one_waiting():
                s = _status(self.checkout_a, env_a)
                return s if len(s["active"]) == 2 and len(s["waiting"]) == 1 else None

            st = _wait_for(two_active_one_waiting)
            ticket_b = next(e["ticket"] for e in st["active"] if e["checkout"] == str(self.checkout_b.resolve()))

            cancel_proc = subprocess.run(
                [str(self.checkout_a / "task"), "test:cancel", "--", ticket_b[:24], "--reason", "targeted stop"],
                cwd=str(self.checkout_a),
                env=env_a,
                capture_output=True,
                text=True,
                timeout=20,
            )
            self.assertEqual(cancel_proc.returncode, 0, cancel_proc.stderr)
            cancel_data = json.loads(cancel_proc.stdout)
            self.assertTrue(cancel_data["released"])
            self.assertEqual(cancel_data["ticket"], ticket_b)
            self.assertEqual(cancel_data["reason"], "targeted stop")

            self.assertNotEqual(proc_b.wait(timeout=15), 0)
            self.assertEqual(proc_c.wait(timeout=15), 0)
            self.assertIsNone(proc_a.poll(), "unaffected ticket A should still be running")

            release_a.write_text("done\n", encoding="utf-8")
            self.assertEqual(proc_a.wait(timeout=15), 0)

            final_st = _status(self.checkout_a, env_a)
            by_checkout = {r["checkout"]: r for r in final_st["recent_receipts"]}
            self.assertEqual(by_checkout[str(self.checkout_a.resolve())]["state"], "passed")
            self.assertEqual(by_checkout[str(self.checkout_b.resolve())]["state"], "cancelled")
            self.assertEqual(by_checkout[str(self.checkout_b.resolve())]["reason"], "targeted stop")
            self.assertEqual(by_checkout[str(self.checkout_c.resolve())]["state"], "passed")
        finally:
            release_a.touch(exist_ok=True)
            for p in (proc_a, proc_b, proc_c):
                if p is not None and p.poll() is None:
                    p.kill()
                    p.wait(timeout=5)

    def test_failed_child_fails_task_and_records_receipt(self) -> None:
        bin_fail = _stage_fake_go_bin(self.tmp, "bin-fail", "exit 7")
        env = self._base_env(bin_fail, capacity=1)
        proc = subprocess.run(
            [str(self.checkout_a / "task"), "go:vet"],
            cwd=str(self.checkout_a),
            env=env,
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(proc.returncode, 7)
        st = _status(self.checkout_a, env)
        self.assertEqual(st["active"], [])
        self.assertEqual(st["recent_receipts"][-1]["state"], "failed")
        self.assertEqual(st["recent_receipts"][-1]["exit_code"], 7)

    def test_supervisor_crash_holds_admission_until_child_retires(self) -> None:
        started_a = self.tmp / "crash-a.started"
        release_child = self.tmp / "crash-a.release"
        bin_a = _stage_fake_go_bin(
            self.tmp,
            "bin-crash-a",
            f'touch "{started_a}"\nwhile [ ! -f "{release_child}" ]; do sleep 0.05; done\nexit 0',
        )
        bin_b = _stage_fake_go_bin(self.tmp, "bin-crash-b", "exit 0")

        env_a = self._base_env(bin_a, capacity=1)
        env_b = self._base_env(bin_b, capacity=1)

        proc_a = subprocess.Popen(
            [str(self.checkout_a / "task"), "go:vet"],
            cwd=str(self.checkout_a),
            env=env_a,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        try:
            _wait_for(lambda: started_a.exists())
            proc_b = subprocess.Popen(
                [str(self.checkout_b / "task"), "go:vet"],
                cwd=str(self.checkout_b),
                env=env_b,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            try:
                _wait_for(lambda: len(_status(self.checkout_a, env_a)["waiting"]) == 1)

                # Crash the supervisor with SIGKILL while its child is still running.
                proc_a.send_signal(signal.SIGKILL)
                proc_a.wait(timeout=10)

                # Because the child inherits the flock lease FD, B must remain queued
                # (no conflicting admission) while the child is still alive.
                time.sleep(0.5)
                mid_st = _status(self.checkout_b, env_b)
                self.assertEqual(len(mid_st["active"]), 1)
                self.assertEqual(len(mid_st["waiting"]), 1)
                self.assertIsNone(proc_b.poll(), "waiting task must not be admitted before crashed child retires")

                # Once the child retires, the kernel releases the flock, stale lease is
                # cleaned up as abandoned, and B proceeds cleanly.
                release_child.write_text("retire\n", encoding="utf-8")
                self.assertEqual(proc_b.wait(timeout=15), 0)

                final_st = _status(self.checkout_b, env_b)
                self.assertEqual(final_st["active"], [])
                self.assertEqual(final_st["waiting"], [])
                states = {r["checkout"]: r["state"] for r in final_st["recent_receipts"]}
                self.assertEqual(states[str(self.checkout_a.resolve())], "abandoned")
                self.assertEqual(states[str(self.checkout_b.resolve())], "passed")
            finally:
                if proc_b.poll() is None:
                    proc_b.kill()
                    proc_b.wait(timeout=5)
        finally:
            release_child.touch(exist_ok=True)
            if proc_a.poll() is None:
                proc_a.kill()
                proc_a.wait(timeout=5)

    def test_same_checkout_exclusive_lock_blocks_peer_even_with_spare_workers(self) -> None:
        (self.checkout_a / "ts" / "node_modules").mkdir(parents=True, exist_ok=True)
        (self.checkout_a / "tsfacts").mkdir(parents=True, exist_ok=True)
        exporter = self.checkout_a / "tsfacts" / "exporter.mjs"
        exporter.write_text("export const v = 1;\n", encoding="utf-8")

        started = self.tmp / "exp.started"
        release = self.tmp / "exp.release"
        bin_dir = self.tmp / "bin-lock"
        bin_dir.mkdir(parents=True, exist_ok=True)
        _make_executable(bin_dir / "git", "#!/usr/bin/env sh\nexit 0\n")
        _make_executable(bin_dir / "node", "#!/usr/bin/env sh\nexit 0\n")
        _make_executable(
            bin_dir / "npm",
            (
                "#!/usr/bin/env sh\n"
                f'touch "{started}"\n'
                f'while [ ! -f "{release}" ]; do sleep 0.05; done\n'
                'for arg in "$@"; do\n'
                '  case "$arg" in\n'
                '    --outfile=*) printf "export const v = 1;\\n" > "${arg#--outfile=}" ;;\n'
                "  esac\n"
                "done\n"
                "exit 0\n"
            ),
        )
        _make_executable(bin_dir / "gofmt", "#!/usr/bin/env sh\nexit 0\n")

        env = self._base_env(bin_dir, capacity=4)
        proc_exp = subprocess.Popen(
            [str(self.checkout_a / "task"), "exporter:check"],
            cwd=str(self.checkout_a),
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        try:
            _wait_for(lambda: started.exists())
            proc_fmt = subprocess.Popen(
                [str(self.checkout_a / "task"), "go:fmt"],
                cwd=str(self.checkout_a),
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            try:
                def one_active_one_waiting():
                    s = _status(self.checkout_a, env)
                    return s if len(s["active"]) == 1 and len(s["waiting"]) == 1 else None

                st = _wait_for(one_active_one_waiting)
                self.assertEqual(st["waiting"][0]["blocker"]["kind"], "checkout_lock")

                proc_other = subprocess.run(
                    [str(self.checkout_b / "task"), "go:fmt"],
                    cwd=str(self.checkout_b),
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=15,
                )
                self.assertEqual(proc_other.returncode, 0, proc_other.stderr)

                release.write_text("go\n", encoding="utf-8")
                self.assertEqual(proc_exp.wait(timeout=15), 0)
                self.assertEqual(proc_fmt.wait(timeout=15), 0)
            finally:
                if proc_fmt.poll() is None:
                    proc_fmt.kill()
                    proc_fmt.wait(timeout=5)
        finally:
            release.touch(exist_ok=True)
            if proc_exp.poll() is None:
                proc_exp.kill()
                proc_exp.wait(timeout=5)

    def test_exporter_check_never_writes_tracked_file_and_catches_deletion(self) -> None:
        (self.checkout_a / "ts" / "node_modules").mkdir(parents=True, exist_ok=True)
        (self.checkout_a / "tsfacts").mkdir(parents=True, exist_ok=True)
        exporter = self.checkout_a / "tsfacts" / "exporter.mjs"
        original_content = "export const committed = true;\n"
        exporter.write_text(original_content, encoding="utf-8")
        # Make tracked exporter read-only to prove exporter:check never opens it for writing.
        exporter.chmod(0o444)

        bin_dir = self.tmp / "bin-exp-diff"
        bin_dir.mkdir(parents=True, exist_ok=True)
        _make_executable(bin_dir / "git", "#!/usr/bin/env sh\nexit 0\n")
        _make_executable(bin_dir / "node", "#!/usr/bin/env sh\nexit 0\n")
        _make_executable(
            bin_dir / "npm",
            (
                "#!/usr/bin/env sh\n"
                'for arg in "$@"; do\n'
                '  case "$arg" in\n'
                '    --outfile=*) printf "export const drifted = true;\\n" > "${arg#--outfile=}" ;;\n'
                "  esac\n"
                "done\n"
                "exit 0\n"
            ),
        )

        env = self._base_env(bin_dir, capacity=2)
        try:
            proc = subprocess.run(
                [str(self.checkout_a / "task"), "exporter:check"],
                cwd=str(self.checkout_a),
                env=env,
                capture_output=True,
                text=True,
                timeout=15,
            )
            self.assertNotEqual(proc.returncode, 0)
            self.assertEqual(exporter.read_text(encoding="utf-8"), original_content)

            # Deleting the tracked file must fail explicitly without recreating it.
            exporter.chmod(0o644)
            exporter.unlink()
            missing_proc = subprocess.run(
                [str(self.checkout_a / "task"), "exporter:check"],
                cwd=str(self.checkout_a),
                env=env,
                capture_output=True,
                text=True,
                timeout=15,
            )
            self.assertNotEqual(missing_proc.returncode, 0)
            self.assertFalse(exporter.exists())
        finally:
            if exporter.exists():
                exporter.chmod(0o644)

    def test_ts_test_forwards_admitted_worker_concurrency(self) -> None:
        (self.checkout_a / "ts" / "node_modules").mkdir(parents=True, exist_ok=True)
        (self.checkout_a / "ts" / "dist-test" / "test").mkdir(parents=True, exist_ok=True)
        (self.checkout_a / "ts" / "dist-test" / "test" / "sample.test.js").write_text("", encoding="utf-8")
        args_log = self.tmp / "node-args.txt"
        bin_dir = self.tmp / "bin-ts-conc"
        bin_dir.mkdir(parents=True, exist_ok=True)
        _make_executable(bin_dir / "npm", "#!/usr/bin/env sh\nexit 0\n")
        _make_executable(bin_dir / "npx", "#!/usr/bin/env sh\nexit 0\n")
        _make_executable(
            bin_dir / "node",
            f'#!/usr/bin/env sh\nprintf "%s\\n" "$@" > "{args_log}"\nexit 0\n',
        )

        env = self._base_env(bin_dir, capacity=2)
        proc = subprocess.run(
            [str(self.checkout_a / "task"), "ts:test"],
            cwd=str(self.checkout_a),
            env=env,
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        recorded = args_log.read_text(encoding="utf-8").splitlines()
        self.assertIn("--test-concurrency=2", recorded)
        self.assertLess(
            recorded.index("--test-concurrency=2"),
            recorded.index("dist-test/test/sample.test.js"),
        )

    def test_malformed_live_lease_fails_closed(self) -> None:
        env = self._base_env(capacity=2)
        queue = sched.Queue(root=self.state_dir, env=env)
        lease_path = queue.leases_dir / "00000000000000000099-deadbeef.lease"
        meta_path = queue.leases_dir / "00000000000000000099-deadbeef.meta.json"
        meta_path.write_text("{corrupt json", encoding="utf-8")
        with lease_path.open("w+", encoding="utf-8") as handle:
            fcntl.flock(handle.fileno(), fcntl.LOCK_EX)
            try:
                proc = subprocess.run(
                    [str(self.checkout_a / "task"), "go:fmt"],
                    cwd=str(self.checkout_a),
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=15,
                )
                self.assertEqual(proc.returncode, 2)
                self.assertIn("refusing", proc.stderr.lower())
            finally:
                fcntl.flock(handle.fileno(), fcntl.LOCK_UN)
                lease_path.unlink(missing_ok=True)
                meta_path.unlink(missing_ok=True)

    def test_invalid_inputs_missing_prereqs_and_fail_closed_scheduler(self) -> None:
        env = self._base_env(capacity=1)

        unknown = subprocess.run(
            [str(self.checkout_a / "task"), "nonexistent:task"],
            cwd=str(self.checkout_a),
            env=env,
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(unknown.returncode, 2)

        bad_cancel = subprocess.run(
            [str(self.checkout_a / "task"), "test:cancel", "--", "00001"],
            cwd=str(self.checkout_a),
            env=env,
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(bad_cancel.returncode, 2)

        bad_cap_env = dict(env)
        bad_cap_env["SNIB_TASK_CAPACITY"] = "0"
        bad_cap = subprocess.run(
            [str(self.checkout_a / "task"), "go:fmt"],
            cwd=str(self.checkout_a),
            env=bad_cap_env,
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(bad_cap.returncode, 2)

        bad_state_env = dict(env)
        bad_state_env["SNIB_TASK_STATE_DIR"] = "/dev/null"
        bad_state = subprocess.run(
            [str(self.checkout_a / "task"), "go:fmt"],
            cwd=str(self.checkout_a),
            env=bad_state_env,
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(bad_state.returncode, 2)

        clean_bin = self.tmp / "only-py"
        clean_bin.mkdir()
        os.symlink(sys.executable, clean_bin / "python3")
        os.symlink(shutil.which("sh") or "/bin/sh", clean_bin / "sh")
        if shutil.which("ps"):
            os.symlink(shutil.which("ps"), clean_bin / "ps")
        no_go_env = dict(env)
        no_go_env["PATH"] = str(clean_bin)
        missing_go = subprocess.run(
            [str(self.checkout_a / "task"), "go:vet"],
            cwd=str(self.checkout_a),
            env=no_go_env,
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(missing_go.returncode, 2)

    def test_live_pressure_reduces_shared_host_capacity(self) -> None:
        idle = sched.sample_host_pressure(
            reserved_workers=0,
            env={"SNIB_TASK_HOST": "shared"},
            cpus_override=16,
            load_override=0.5,
            memory_override=(64 << 30, 48 << 30),
        )
        self.assertEqual(idle["base_workers"], 12)
        self.assertEqual(idle["effective_workers"], 12)
        self.assertFalse(idle["pressure_limited"])

        busy = sched.sample_host_pressure(
            reserved_workers=0,
            env={"SNIB_TASK_HOST": "shared"},
            cpus_override=16,
            load_override=11.5,
            memory_override=(64 << 30, 48 << 30),
        )
        self.assertEqual(busy["effective_workers"], 4)
        self.assertTrue(busy["pressure_limited"])

        low_mem = sched.sample_host_pressure(
            reserved_workers=0,
            env={"SNIB_TASK_HOST": "shared"},
            cpus_override=16,
            load_override=0.5,
            memory_override=(64 << 30, 4 << 30),
        )
        self.assertEqual(low_mem["effective_workers"], 2)
        self.assertTrue(low_mem["pressure_limited"])


if __name__ == "__main__":
    unittest.main()
