#!/usr/bin/env python3
"""Host-local admission scheduler for standalone snib verification.

Coordinates concurrent verification across independent clones and worktrees on
the same host using flock-backed leases outside the repository, bounded worker
budgets aware of live host pressure, per-checkout reader/writer locks, live
status inspection, and reasoned targeted cancellation.
"""

from __future__ import annotations

import contextlib
import errno
import fcntl
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time
import uuid

MAX_RECEIPTS = 64
MAX_CANCELLATIONS = 64
POLL_SECONDS = 0.25
NOTICE_INTERVAL_SECONDS = 15.0
CANCEL_GRACE_SECONDS = 10.0
KILL_GRACE_SECONDS = 5.0
BYTES_PER_WORKER = 2 << 30  # 2 GiB per worker keeps parallel builds out of swap.


def default_state_dir(env: dict[str, str] | None = None) -> Path:
    """Return the user-private scheduler state directory outside any checkout."""
    mapping = os.environ if env is None else env
    override = mapping.get("SNIB_TASK_STATE_DIR")
    if override is not None:
        if not override.strip():
            raise ValueError("SNIB_TASK_STATE_DIR must not be empty")
        return Path(override)
    xdg = mapping.get("XDG_STATE_HOME")
    base = Path(xdg) if xdg else Path.home() / ".local" / "state"
    return base / "snib-task"


def _atomic_write_json(path: Path, payload: dict) -> None:
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix=".tmp-", suffix=".json", dir=str(path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            json.dump(payload, handle, indent=2, sort_keys=True)
            handle.write("\n")
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_name, path)
    except BaseException:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise


def _read_json(path: Path) -> dict:
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        return data if isinstance(data, dict) else {}
    except (OSError, json.JSONDecodeError):
        return {}


def _cgroup_memory_limit_bytes() -> int | None:
    for candidate in ("/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"):
        path = Path(candidate)
        try:
            raw = path.read_text(encoding="utf-8").strip()
        except OSError:
            continue
        if not raw or raw == "max" or not raw.isdigit():
            continue
        value = int(raw)
        if 0 < value < (1 << 60):
            return value
    return None


def _darwin_available_memory_bytes() -> int | None:
    try:
        out = subprocess.check_output(["vm_stat"], text=True, timeout=3)
    except (OSError, subprocess.SubprocessError):
        return None
    page_size = 4096
    first_line = out.splitlines()[0] if out else ""
    match = re.search(r"page size of (\d+) bytes", first_line)
    if match:
        page_size = int(match.group(1))
    pages = 0
    for line in out.splitlines()[1:]:
        if line.startswith(("Pages free:", "Pages inactive:", "Pages speculative:", "Pages purgeable:")):
            parts = line.split(":", 1)[1].strip().rstrip(".")
            if parts.isdigit():
                pages += int(parts)
    return pages * page_size if pages > 0 else None


def host_memory_bytes() -> tuple[int | None, int | None]:
    """Return (total_bytes, available_bytes) best-effort without raising."""
    total: int | None = None
    available: int | None = None
    meminfo = Path("/proc/meminfo")
    if meminfo.is_file():
        try:
            for line in meminfo.read_text(encoding="utf-8").splitlines():
                key, _, rest = line.partition(":")
                parts = rest.split()
                if not parts or not parts[0].isdigit():
                    continue
                if key == "MemTotal":
                    total = int(parts[0]) * 1024
                elif key == "MemAvailable":
                    available = int(parts[0]) * 1024
        except OSError:
            pass
    if total is None:
        try:
            total = os.sysconf("SC_PAGE_SIZE") * os.sysconf("SC_PHYS_PAGES")
        except (AttributeError, ValueError, OSError):
            total = None
    if available is None and sys.platform == "darwin":
        available = _darwin_available_memory_bytes()
    cgroup = _cgroup_memory_limit_bytes()
    if cgroup is not None:
        total = cgroup if total is None else min(total, cgroup)
        if available is not None:
            available = min(available, total)
    return total, available


def host_load_1m() -> float | None:
    try:
        return round(os.getloadavg()[0], 2)
    except (AttributeError, OSError):
        return None


def sample_host_pressure(
    reserved_workers: int = 0,
    env: dict[str, str] | None = None,
    *,
    cpus_override: int | None = None,
    load_override: float | None = None,
    memory_override: tuple[int | None, int | None] | None = None,
) -> dict:
    """Compute base and pressure-adjusted worker budgets for the host."""
    mapping = os.environ if env is None else env
    host_mode = mapping.get("SNIB_TASK_HOST", "shared").strip().lower()
    if host_mode not in {"shared", "dedicated"}:
        raise ValueError("SNIB_TASK_HOST must be 'shared' or 'dedicated'")
    dedicated = host_mode == "dedicated"

    cpus = cpus_override if cpus_override is not None else (os.cpu_count() or 1)
    load_1m = load_override if load_override is not None else host_load_1m()
    total_bytes, avail_bytes = memory_override if memory_override is not None else host_memory_bytes()

    configured = mapping.get("SNIB_TASK_CAPACITY")
    explicit_capacity: int | None = None
    if configured is not None:
        if not configured.isdigit() or int(configured) < 1:
            raise ValueError("SNIB_TASK_CAPACITY must be a positive integer")
        explicit_capacity = int(configured)

    mem_total_workers = max(1, total_bytes // BYTES_PER_WORKER) if total_bytes else cpus
    cpu_base = cpus if dedicated else max(1, (cpus * 3) // 4)
    base_workers = explicit_capacity if explicit_capacity is not None else max(1, min(cpu_base, mem_total_workers))

    effective_workers = base_workers
    pressure_reasons: list[str] = []

    # On shared hosts without an explicit capacity override, reduce available
    # admission budget when other sessions consume CPU or memory.
    if explicit_capacity is None and not dedicated:
        if load_1m is not None:
            cpu_headroom = max(0, int(cpus - load_1m))
            load_cap = max(1, reserved_workers + cpu_headroom)
            if load_cap < effective_workers:
                effective_workers = load_cap
                pressure_reasons.append(f"load_1m={load_1m:.2f}/{cpus}")
        if avail_bytes is not None:
            mem_headroom = max(0, avail_bytes // BYTES_PER_WORKER)
            mem_cap = max(1, reserved_workers + mem_headroom)
            if mem_cap < effective_workers:
                effective_workers = mem_cap
                pressure_reasons.append(f"available_memory_mib={avail_bytes // (1 << 20)}")

    available_workers = max(0, effective_workers - reserved_workers)
    return {
        "host_mode": host_mode,
        "cpus": cpus,
        "load_1m": load_1m,
        "memory_total_mib": total_bytes // (1 << 20) if total_bytes is not None else None,
        "memory_available_mib": avail_bytes // (1 << 20) if avail_bytes is not None else None,
        "base_workers": base_workers,
        "effective_workers": effective_workers,
        "reserved_workers": reserved_workers,
        "available_workers": available_workers,
        "pressure_limited": bool(pressure_reasons),
        "pressure_reasons": pressure_reasons,
    }


def process_identity(pid: int) -> str | None:
    """Return the process start timestamp string from ps, or None if absent."""
    if pid <= 0:
        return None
    try:
        proc = subprocess.run(
            ["ps", "-p", str(pid), "-o", "lstart="],
            capture_output=True,
            text=True,
            timeout=5,
            env={**os.environ, "LC_ALL": "C"},
        )
    except (OSError, subprocess.SubprocessError):
        return None
    if proc.returncode != 0:
        return None
    text = " ".join(proc.stdout.strip().split())
    return text or None


def pid_matches_identity(pid: int | None, expected: str | None) -> bool:
    if not pid or pid <= 0:
        return False
    current = process_identity(pid)
    if current is None:
        return False
    if expected is None:
        return True
    return current == expected


def foreground_git_environment(environment: dict[str, str]) -> dict[str, str]:
    """Prevent detached git daemons from outliving a verification run."""
    env = dict(environment)
    count = int(env.get("GIT_CONFIG_COUNT", "0"))
    present = {
        (env.get(f"GIT_CONFIG_KEY_{i}"), env.get(f"GIT_CONFIG_VALUE_{i}"))
        for i in range(count)
    }
    for key, value in (
        ("core.fsmonitor", "false"),
        ("gc.autoDetach", "false"),
        ("maintenance.autoDetach", "false"),
    ):
        if (key, value) not in present:
            env[f"GIT_CONFIG_KEY_{count}"] = key
            env[f"GIT_CONFIG_VALUE_{count}"] = value
            count += 1
    env["GIT_CONFIG_COUNT"] = str(count)
    return env


def checkout_lock_conflicts(candidate: dict, active: dict) -> bool:
    """Two tasks in the same checkout conflict if either holds an exclusive lock."""
    if candidate.get("checkout") != active.get("checkout"):
        return False
    return candidate.get("checkout_lock") == "exclusive" or active.get("checkout_lock") == "exclusive"


class Queue:
    """Flock-backed cross-checkout admission queue."""

    def __init__(self, root: Path | None = None, env: dict[str, str] | None = None):
        self.env = dict(os.environ if env is None else env)
        self.root = default_state_dir(self.env) if root is None else Path(root)
        self.leases_dir = self.root / "leases"
        self.receipts_dir = self.root / "receipts"
        self.cancellations_path = self.root / "cancellations.json"
        self.lock_path = self.root / "queue.lock"
        self._init_dirs()

    def _init_dirs(self) -> None:
        try:
            for directory in (self.root, self.leases_dir, self.receipts_dir):
                directory.mkdir(mode=0o700, parents=True, exist_ok=True)
            st = self.root.stat()
            if st.st_uid != os.getuid():
                raise PermissionError(f"scheduler state directory {self.root} belongs to another user")
            self.root.chmod(0o700)
        except OSError as exc:
            raise RuntimeError(f"cannot initialize scheduler state directory {self.root}: {exc}") from exc

    @contextlib.contextmanager
    def locked(self):
        with self.lock_path.open("a+") as handle:
            fcntl.flock(handle.fileno(), fcntl.LOCK_EX)
            try:
                yield
            finally:
                fcntl.flock(handle.fileno(), fcntl.LOCK_UN)

    def _next_sequence(self) -> int:
        seq_path = self.root / "sequence"
        current = 0
        try:
            raw = seq_path.read_text(encoding="utf-8").strip()
            if raw.isdigit():
                current = int(raw)
        except OSError:
            pass
        nxt = current + 1
        fd, tmp = tempfile.mkstemp(prefix=".seq-", dir=str(self.root))
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as handle:
                handle.write(f"{nxt}\n")
                handle.flush()
            os.replace(tmp, seq_path)
        except BaseException:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            raise
        return nxt

    def _write_receipt_unlocked(self, receipt: dict) -> None:
        ticket = receipt.get("ticket")
        if not ticket:
            return
        _atomic_write_json(self.receipts_dir / f"{ticket}.json", receipt)
        files = sorted(self.receipts_dir.glob("*.json"))
        for old in files[:-MAX_RECEIPTS]:
            old.unlink(missing_ok=True)

    def write_receipt(self, receipt: dict) -> None:
        with self.locked():
            self._write_receipt_unlocked(receipt)

    def _scan_leases_unlocked(self) -> list[dict]:
        """Return live leases; clean up any stale (unlocked) leases from crashed processes."""
        live: list[dict] = []
        for path in sorted(self.leases_dir.glob("*.lease")):
            stale_entry: dict | None = None
            try:
                with path.open("r+", encoding="utf-8") as handle:
                    try:
                        fcntl.flock(handle.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
                    except BlockingIOError:
                        raw = handle.read().strip()
                        try:
                            entry = json.loads(raw)
                        except json.JSONDecodeError:
                            entry = {
                                "ticket": path.stem,
                                "task": "unknown",
                                "state": "running",
                                "workers_requested": 1,
                                "workers_granted": 1,
                                "checkout": "",
                                "checkout_lock": "exclusive",
                            }
                        live.append(entry)
                    else:
                        raw = handle.read().strip()
                        try:
                            stale_entry = json.loads(raw)
                        except json.JSONDecodeError:
                            stale_entry = {"ticket": path.stem, "task": "unknown"}
                        fcntl.flock(handle.fileno(), fcntl.LOCK_UN)
            except FileNotFoundError:
                continue
            if stale_entry is not None:
                path.unlink(missing_ok=True)
                cancel_marker = self.leases_dir / f"{stale_entry.get('ticket', path.stem)}.cancel.json"
                cancel_info = _read_json(cancel_marker) if cancel_marker.exists() else {}
                cancel_marker.unlink(missing_ok=True)
                state = "cancelled" if cancel_info else "abandoned"
                receipt = {
                    "ticket": stale_entry.get("ticket", path.stem),
                    "task": stale_entry.get("task", "unknown"),
                    "checkout": stale_entry.get("checkout", ""),
                    "state": state,
                    "exit_code": -9 if state == "abandoned" else 130,
                    "reason": cancel_info.get("reason", "owner process exited without releasing lease"),
                    "workers_granted": stale_entry.get("workers_granted", 0),
                    "queued_at": stale_entry.get("queued_at"),
                    "started_at": stale_entry.get("started_at"),
                    "finished_at": time.time(),
                    "pid": stale_entry.get("pid"),
                }
                self._write_receipt_unlocked(receipt)
        live.sort(key=lambda item: item.get("ticket", ""))
        return live

    def _explain_blocker(self, candidate: dict, entries: list[dict], pressure: dict) -> dict | None:
        running = [e for e in entries if e.get("state") == "running"]
        older_queued = [
            e for e in entries
            if e.get("state") == "queued" and e.get("ticket", "") < candidate.get("ticket", "")
        ]

        # 1. Check same-checkout lock conflict against running or older queued tickets.
        for active in running:
            if checkout_lock_conflicts(candidate, active):
                return {
                    "kind": "checkout_lock",
                    "holder": active["ticket"],
                    "holder_task": active.get("task"),
                    "reason": f"waiting for {active.get('task')} ({active['ticket']}) in same checkout",
                }
        for prior in older_queued:
            if checkout_lock_conflicts(candidate, prior):
                return {
                    "kind": "checkout_lock_fifo",
                    "ahead": prior["ticket"],
                    "ahead_task": prior.get("task"),
                    "reason": f"queued behind {prior.get('task')} ({prior['ticket']}) in same checkout",
                }

        # 2. Check worker capacity (FIFO: older non-checkout-blocked queued work gets priority).
        min_workers = max(1, int(candidate.get("workers_min", 1)))
        available = pressure["available_workers"]
        if available < min_workers:
            return {
                "kind": "workers",
                "available_workers": available,
                "required_workers": min_workers,
                "effective_workers": pressure["effective_workers"],
                "pressure_limited": pressure["pressure_limited"],
                "reason": (
                    f"waiting for worker budget ({available}/{pressure['effective_workers']} available, "
                    f"need at least {min_workers})"
                ),
            }

        # Respect FIFO among earlier queued tickets that are not themselves checkout-blocked.
        for prior in older_queued:
            prior_checkout_blocked = any(checkout_lock_conflicts(prior, active) for active in running)
            if not prior_checkout_blocked:
                return {
                    "kind": "fifo",
                    "ahead": prior["ticket"],
                    "ahead_task": prior.get("task"),
                    "reason": f"queued behind {prior.get('task')} ({prior['ticket']})",
                }

        return None

    def status(self) -> dict:
        with self.locked():
            entries = self._scan_leases_unlocked()
            reserved = sum(
                int(e.get("workers_granted", 0))
                for e in entries
                if e.get("state") == "running"
            )
            pressure = sample_host_pressure(reserved_workers=reserved, env=self.env)
            active = [e for e in entries if e.get("state") == "running"]
            waiting = []
            for e in entries:
                if e.get("state") == "queued":
                    item = dict(e)
                    item["blocker"] = self._explain_blocker(e, entries, pressure)
                    waiting.append(item)
            receipts = []
            for path in sorted(self.receipts_dir.glob("*.json"))[-16:]:
                data = _read_json(path)
                if data:
                    receipts.append(data)
            cancellations = _read_json(self.cancellations_path).get("cancellations", [])[-16:]
            return {
                "state_dir": str(self.root),
                "host": {
                    "mode": pressure["host_mode"],
                    "cpus": pressure["cpus"],
                    "load_1m": pressure["load_1m"],
                    "memory_total_mib": pressure["memory_total_mib"],
                    "memory_available_mib": pressure["memory_available_mib"],
                },
                "capacity": {
                    "base_workers": pressure["base_workers"],
                    "effective_workers": pressure["effective_workers"],
                    "reserved_workers": pressure["reserved_workers"],
                    "available_workers": pressure["available_workers"],
                    "pressure_limited": pressure["pressure_limited"],
                    "pressure_reasons": pressure["pressure_reasons"],
                },
                "active": active,
                "waiting": waiting,
                "recent_receipts": receipts,
                "recent_cancellations": cancellations,
            }

    def cancel(self, prefix: str, reason: str) -> dict:
        if not prefix or not reason or not reason.strip():
            raise ValueError('usage: ./task test:cancel -- <ticket> --reason "<why>"')
        with self.locked():
            entries = self._scan_leases_unlocked()
            matches = [e for e in entries if e.get("ticket", "").startswith(prefix)]
            exact = [e for e in matches if e.get("ticket") == prefix]
            if len(exact) == 1:
                target = exact[0]
            elif len(matches) == 1:
                target = matches[0]
            elif not matches:
                raise ValueError(f"no active or waiting ticket matches {prefix!r}; run ./task test:status")
            else:
                listed = ", ".join(f"{e['task']} ({e['ticket']})" for e in matches)
                raise ValueError(f"ticket prefix {prefix!r} is ambiguous ({len(matches)} matches): {listed}")

            record = {
                "ticket": target["ticket"],
                "task": target.get("task"),
                "checkout": target.get("checkout"),
                "state_at_cancel": target.get("state"),
                "reason": reason.strip(),
                "cancelled_at": time.time(),
                "cancelled_by_pid": os.getpid(),
            }
            # Write targeted cancel marker before signalling so the owner records the exact reason.
            _atomic_write_json(self.leases_dir / f"{target['ticket']}.cancel.json", record)
            history = _read_json(self.cancellations_path).get("cancellations", [])
            if not isinstance(history, list):
                history = []
            history = [item for item in history if isinstance(item, dict)][-(MAX_CANCELLATIONS - 1):]
            history.append(record)
            _atomic_write_json(self.cancellations_path, {"cancellations": history})

        pid = target.get("pid")
        expected_identity = target.get("owner_identity")
        owner_signalled = False
        if pid_matches_identity(pid, expected_identity):
            try:
                os.kill(int(pid), signal.SIGTERM)
                owner_signalled = True
            except ProcessLookupError:
                pass

        released = self._await_release(target["ticket"], CANCEL_GRACE_SECONDS if owner_signalled else 1.0)
        escalated = False
        if not released and pid_matches_identity(pid, expected_identity):
            escalated = True
            child_pid = target.get("child_pid")
            child_id = target.get("child_identity")
            if child_pid and pid_matches_identity(child_pid, child_id):
                try:
                    os.killpg(int(child_pid), signal.SIGKILL)
                except OSError:
                    try:
                        os.kill(int(child_pid), signal.SIGKILL)
                    except OSError:
                        pass
            try:
                os.kill(int(pid), signal.SIGKILL)
            except ProcessLookupError:
                pass
            released = self._await_release(target["ticket"], KILL_GRACE_SECONDS)

        return {
            **record,
            "owner_signalled": owner_signalled,
            "escalated_sigkill": escalated,
            "released": released,
        }

    def _await_release(self, ticket: str, timeout: float) -> bool:
        deadline = time.monotonic() + timeout
        while True:
            with self.locked():
                entries = self._scan_leases_unlocked()
                if all(e.get("ticket") != ticket for e in entries):
                    return True
            if time.monotonic() >= deadline:
                return False
            time.sleep(0.1)


class Lease:
    """Context-managed admission lease for one scheduled task invocation."""

    def __init__(
        self,
        queue: Queue,
        task: str,
        checkout: Path,
        *,
        checkout_lock: str = "shared",
        workers_requested: int | None = None,
        workers_min: int = 1,
    ):
        self.queue = queue
        self.task = task
        self.checkout = str(checkout.resolve())
        self.checkout_lock = checkout_lock
        self.workers_requested = workers_requested
        self.workers_min = max(1, workers_min)
        self.path: Path | None = None
        self.handle = None
        self.entry: dict = {}
        self._cancel_reason: str | None = None
        self._interrupted_signal: int | None = None
        self._child_proc: subprocess.Popen | None = None

    def __enter__(self) -> "Lease":
        with self.queue.locked():
            self.queue._scan_leases_unlocked()
            seq = self.queue._next_sequence()
            ticket = f"{seq:020d}-{uuid.uuid4().hex[:8]}"
            pressure = sample_host_pressure(env=self.queue.env)
            requested = (
                self.workers_requested
                if self.workers_requested is not None
                else pressure["base_workers"]
            )
            requested = max(1, min(requested, pressure["base_workers"]))
            self.entry = {
                "ticket": ticket,
                "task": self.task,
                "checkout": self.checkout,
                "checkout_lock": self.checkout_lock,
                "state": "queued",
                "workers_requested": requested,
                "workers_min": min(self.workers_min, requested),
                "workers_granted": 0,
                "pid": os.getpid(),
                "owner_identity": process_identity(os.getpid()),
                "queued_at": time.time(),
            }
            self.path = self.queue.leases_dir / f"{ticket}.lease"
            self.handle = self.path.open("x+", encoding="utf-8")
            fcntl.flock(self.handle.fileno(), fcntl.LOCK_EX)
            self._write_entry()
        return self

    def _write_entry(self) -> None:
        if self.handle is None:
            return
        body = json.dumps(self.entry, sort_keys=True)
        size = os.fstat(self.handle.fileno()).st_size
        body = body.ljust(max(len(body), size))
        self.handle.seek(0)
        self.handle.write(body)
        self.handle.flush()

    def _read_cancel_marker(self) -> str | None:
        marker = self.queue.leases_dir / f"{self.entry['ticket']}.cancel.json"
        if marker.exists():
            info = _read_json(marker)
            return info.get("reason") or "cancelled"
        return None

    def wait_for_admission(self) -> int:
        """Block until admitted, returning the granted worker count."""
        last_notice = 0.0
        last_reason = None
        while True:
            if self._interrupted_signal is not None:
                raise InterruptedError(f"interrupted by signal {self._interrupted_signal}")
            with self.queue.locked():
                entries = self.queue._scan_leases_unlocked()
                reserved = sum(
                    int(e.get("workers_granted", 0))
                    for e in entries
                    if e.get("state") == "running"
                )
                pressure = sample_host_pressure(reserved_workers=reserved, env=self.queue.env)
                blocker = self.queue._explain_blocker(self.entry, entries, pressure)
                if blocker is None:
                    grant = min(self.entry["workers_requested"], pressure["available_workers"])
                    grant = max(self.entry["workers_min"], grant)
                    self.entry["state"] = "running"
                    self.entry["workers_granted"] = grant
                    self.entry["started_at"] = time.time()
                    self.entry.pop("blocker", None)
                    self._write_entry()
                    return grant
                self.entry["blocker"] = blocker
                self._write_entry()
                now = time.monotonic()
                reason = blocker.get("reason")
                if reason != last_reason or (now - last_notice) >= NOTICE_INTERVAL_SECONDS:
                    print(
                        f"snib task: queued ({self.entry['ticket']}): {reason}",
                        file=sys.stderr,
                        flush=True,
                    )
                    last_notice = now
                    last_reason = reason
            time.sleep(POLL_SECONDS)

    def set_child(self, proc: subprocess.Popen | None) -> None:
        self._child_proc = proc
        if proc is None:
            self.entry.pop("child_pid", None)
            self.entry.pop("child_identity", None)
        else:
            self.entry["child_pid"] = proc.pid
            self.entry["child_identity"] = process_identity(proc.pid)
        self._write_entry()

    def terminate_child(self) -> None:
        proc = self._child_proc
        if proc is None or proc.poll() is not None:
            return
        try:
            os.killpg(proc.pid, signal.SIGTERM)
        except OSError:
            try:
                proc.terminate()
            except OSError:
                pass
        deadline = time.monotonic() + 5.0
        while proc.poll() is None and time.monotonic() < deadline:
            time.sleep(0.05)
        if proc.poll() is None:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except OSError:
                try:
                    proc.kill()
                except OSError:
                    pass
            try:
                proc.wait(timeout=3.0)
            except subprocess.TimeoutExpired:
                pass

    def finalize(self, state: str, exit_code: int, reason: str | None = None) -> dict:
        finished = time.time()
        started = self.entry.get("started_at")
        cancel_reason = self._read_cancel_marker()
        if cancel_reason is not None:
            state = "cancelled"
            reason = cancel_reason
        receipt = {
            "ticket": self.entry.get("ticket"),
            "task": self.entry.get("task"),
            "checkout": self.entry.get("checkout"),
            "state": state,
            "exit_code": exit_code,
            "workers_granted": self.entry.get("workers_granted", 0),
            "queued_at": self.entry.get("queued_at"),
            "started_at": started,
            "finished_at": finished,
            "duration_seconds": round(finished - started, 3) if started else 0.0,
            "pid": self.entry.get("pid"),
        }
        if reason:
            receipt["reason"] = reason
        self.queue.write_receipt(receipt)
        return receipt

    def __exit__(self, exc_type, exc, tb) -> None:
        try:
            self.terminate_child()
        finally:
            if self.path is not None:
                cancel_marker = self.queue.leases_dir / f"{self.entry.get('ticket', '')}.cancel.json"
                cancel_marker.unlink(missing_ok=True)
                self.path.unlink(missing_ok=True)
            if self.handle is not None:
                try:
                    fcntl.flock(self.handle.fileno(), fcntl.LOCK_UN)
                except OSError:
                    pass
                self.handle.close()
                self.handle = None


@contextlib.contextmanager
def scheduled_lease(
    queue: Queue,
    task: str,
    checkout: Path,
    *,
    checkout_lock: str = "shared",
    workers_requested: int | None = None,
    workers_min: int = 1,
):
    """Acquire a lease, install signal handlers for clean cancellation, and yield (lease, workers)."""
    lease = Lease(
        queue,
        task,
        checkout,
        checkout_lock=checkout_lock,
        workers_requested=workers_requested,
        workers_min=workers_min,
    )
    prev_int = signal.getsignal(signal.SIGINT)
    prev_term = signal.getsignal(signal.SIGTERM)

    def _handle_signal(signum, _frame):
        lease._interrupted_signal = signum
        lease.terminate_child()
        raise InterruptedError(f"received signal {signum}")

    with lease:
        signal.signal(signal.SIGINT, _handle_signal)
        signal.signal(signal.SIGTERM, _handle_signal)
        try:
            try:
                workers = lease.wait_for_admission()
            except InterruptedError as exc:
                lease.finalize("cancelled", 130, reason=str(exc))
                raise
            yield lease, workers
        finally:
            signal.signal(signal.SIGINT, prev_int)
            signal.signal(signal.SIGTERM, prev_term)
