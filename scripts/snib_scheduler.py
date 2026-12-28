#!/usr/bin/env python3
"""Host-local admission scheduler for standalone snib verification."""

from __future__ import annotations

import contextlib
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

MAX_HISTORY = 64
POLL_SECONDS = 0.25
NOTICE_INTERVAL = 15.0
CANCEL_GRACE = 10.0
KILL_GRACE = 5.0
BYTES_PER_WORKER = 2 << 30
REQUIRED_META = ("ticket", "task", "checkout", "checkout_lock", "state", "workers_granted")


def default_state_dir(env: dict[str, str] | None = None) -> Path:
    mapping = os.environ if env is None else env
    override = mapping.get("SNIB_TASK_STATE_DIR")
    if override is not None:
        if not override.strip():
            raise ValueError("SNIB_TASK_STATE_DIR must not be empty")
        return Path(override)
    xdg = mapping.get("XDG_STATE_HOME")
    return (Path(xdg) if xdg else Path.home() / ".local" / "state") / "snib-task"


def _atomic_write_json(path: Path, payload: dict) -> None:
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".tmp-", suffix=".json", dir=str(path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(payload, f, indent=2, sort_keys=True)
            f.write("\n")
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def _read_json(path: Path) -> dict:
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        return data if isinstance(data, dict) else {}
    except (OSError, json.JSONDecodeError):
        return {}


def _read_live_meta(meta_path: Path, ticket: str) -> dict:
    """Validate live lease metadata; fail closed on any corruption or missing fields."""
    try:
        data = json.loads(meta_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise RuntimeError(f"corrupted or unreadable live lease metadata for {ticket}; refusing admission: {exc}") from exc
    if (
        not isinstance(data, dict)
        or any(k not in data for k in REQUIRED_META)
        or data.get("state") not in {"queued", "running"}
        or not isinstance(data.get("workers_granted"), int)
        or data["workers_granted"] < 0
        or data.get("checkout_lock") not in {"shared", "exclusive"}
    ):
        raise RuntimeError(f"invalid or incomplete live lease metadata for {ticket}; refusing admission")
    return data


def _cgroup_memory_limit() -> int | None:
    for p in ("/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"):
        try:
            raw = Path(p).read_text(encoding="utf-8").strip()
            if raw.isdigit() and 0 < int(raw) < (1 << 60):
                return int(raw)
        except OSError:
            continue
    return None


def _darwin_available_memory() -> int | None:
    try:
        out = subprocess.check_output(["vm_stat"], text=True, timeout=3)
    except (OSError, subprocess.SubprocessError):
        return None
    lines = out.splitlines()
    m = re.search(r"page size of (\d+) bytes", lines[0]) if lines else None
    page_size = int(m.group(1)) if m else 4096
    pages = 0
    for line in lines[1:]:
        if line.startswith(("Pages free:", "Pages inactive:", "Pages speculative:", "Pages purgeable:")):
            val = line.split(":", 1)[1].strip().rstrip(".")
            if val.isdigit():
                pages += int(val)
    return pages * page_size if pages > 0 else None


def host_memory_bytes() -> tuple[int | None, int | None]:
    total = avail = None
    meminfo = Path("/proc/meminfo")
    if meminfo.is_file():
        try:
            for line in meminfo.read_text(encoding="utf-8").splitlines():
                k, _, rest = line.partition(":")
                parts = rest.split()
                if parts and parts[0].isdigit():
                    if k == "MemTotal":
                        total = int(parts[0]) * 1024
                    elif k == "MemAvailable":
                        avail = int(parts[0]) * 1024
        except OSError:
            pass
    if total is None:
        try:
            total = os.sysconf("SC_PAGE_SIZE") * os.sysconf("SC_PHYS_PAGES")
        except (AttributeError, ValueError, OSError):
            pass
    if avail is None and sys.platform == "darwin":
        avail = _darwin_available_memory()
    cgroup = _cgroup_memory_limit()
    if cgroup is not None:
        total = cgroup if total is None else min(total, cgroup)
        if avail is not None:
            avail = min(avail, total)
    return total, avail


def sample_host_pressure(
    reserved_workers: int = 0,
    env: dict[str, str] | None = None,
    *,
    cpus_override: int | None = None,
    load_override: float | None = None,
    memory_override: tuple[int | None, int | None] | None = None,
) -> dict:
    mapping = os.environ if env is None else env
    mode = mapping.get("SNIB_TASK_HOST", "shared").strip().lower()
    if mode not in {"shared", "dedicated"}:
        raise ValueError("SNIB_TASK_HOST must be 'shared' or 'dedicated'")
    dedicated = mode == "dedicated"

    cpus = cpus_override if cpus_override is not None else (os.cpu_count() or 1)
    if load_override is not None:
        load_1m = load_override
    else:
        try:
            load_1m = round(os.getloadavg()[0], 2)
        except (AttributeError, OSError):
            load_1m = None
    total_b, avail_b = memory_override if memory_override is not None else host_memory_bytes()

    cfg = mapping.get("SNIB_TASK_CAPACITY")
    explicit: int | None = None
    if cfg is not None:
        if not cfg.isdigit() or int(cfg) < 1:
            raise ValueError("SNIB_TASK_CAPACITY must be a positive integer")
        explicit = int(cfg)

    mem_workers = max(1, total_b // BYTES_PER_WORKER) if total_b else cpus
    cpu_base = cpus if dedicated else max(1, (cpus * 3) // 4)
    base = explicit if explicit is not None else max(1, min(cpu_base, mem_workers))

    effective = base
    reasons: list[str] = []
    if explicit is None and not dedicated:
        if load_1m is not None:
            cap = max(1, reserved_workers + max(0, int(cpus - load_1m)))
            if cap < effective:
                effective = cap
                reasons.append(f"load_1m={load_1m:.2f}/{cpus}")
        if avail_b is not None:
            cap = max(1, reserved_workers + max(0, avail_b // BYTES_PER_WORKER))
            if cap < effective:
                effective = cap
                reasons.append(f"available_memory_mib={avail_b // (1 << 20)}")

    return {
        "host_mode": mode,
        "cpus": cpus,
        "load_1m": load_1m,
        "memory_total_mib": total_b // (1 << 20) if total_b is not None else None,
        "memory_available_mib": avail_b // (1 << 20) if avail_b is not None else None,
        "base_workers": base,
        "effective_workers": effective,
        "reserved_workers": reserved_workers,
        "available_workers": max(0, effective - reserved_workers),
        "pressure_limited": bool(reasons),
        "pressure_reasons": reasons,
    }


def process_identity(pid: int) -> str | None:
    if pid <= 0:
        return None
    try:
        proc = subprocess.run(
            ["ps", "-p", str(pid), "-o", "lstart="],
            capture_output=True, text=True, timeout=5, env={**os.environ, "LC_ALL": "C"},
        )
    except (OSError, subprocess.SubprocessError):
        return None
    if proc.returncode != 0:
        return None
    return " ".join(proc.stdout.strip().split()) or None


def pid_matches_identity(pid: int | None, expected: str | None) -> bool:
    if not pid or pid <= 0:
        return False
    cur = process_identity(pid)
    return cur is not None and (expected is None or cur == expected)


def foreground_git_environment(environment: dict[str, str]) -> dict[str, str]:
    """Prevent detached git daemons from inheriting leases and outliving a run."""
    env = dict(environment)
    n = int(env.get("GIT_CONFIG_COUNT", "0"))
    present = {(env.get(f"GIT_CONFIG_KEY_{i}"), env.get(f"GIT_CONFIG_VALUE_{i}")) for i in range(n)}
    for k, v in (("core.fsmonitor", "false"), ("gc.autoDetach", "false"), ("maintenance.autoDetach", "false")):
        if (k, v) not in present:
            env[f"GIT_CONFIG_KEY_{n}"], env[f"GIT_CONFIG_VALUE_{n}"] = k, v
            n += 1
    env["GIT_CONFIG_COUNT"] = str(n)
    return env


def checkout_lock_conflicts(candidate: dict, active: dict) -> bool:
    return (
        candidate.get("checkout") == active.get("checkout")
        and (candidate.get("checkout_lock") == "exclusive" or active.get("checkout_lock") == "exclusive")
    )


class Queue:
    """Flock-backed cross-checkout admission queue."""

    def __init__(self, root: Path | None = None, env: dict[str, str] | None = None):
        self.env = dict(os.environ if env is None else env)
        self.root = default_state_dir(self.env) if root is None else Path(root)
        self.leases_dir = self.root / "leases"
        self.receipts_dir = self.root / "receipts"
        self.cancellations_path = self.root / "cancellations.json"
        self.lock_path = self.root / "queue.lock"
        try:
            for d in (self.root, self.leases_dir, self.receipts_dir):
                d.mkdir(mode=0o700, parents=True, exist_ok=True)
            if self.root.stat().st_uid != os.getuid():
                raise PermissionError(f"scheduler state directory {self.root} belongs to another user")
            self.root.chmod(0o700)
        except OSError as exc:
            raise RuntimeError(f"cannot initialize scheduler state directory {self.root}: {exc}") from exc

    @contextlib.contextmanager
    def locked(self):
        with self.lock_path.open("a+") as f:
            fcntl.flock(f.fileno(), fcntl.LOCK_EX)
            try:
                yield
            finally:
                fcntl.flock(f.fileno(), fcntl.LOCK_UN)

    def _meta_path(self, ticket: str) -> Path:
        return self.leases_dir / f"{ticket}.meta.json"

    def _lease_path(self, ticket: str) -> Path:
        return self.leases_dir / f"{ticket}.lease"

    def _cancel_path(self, ticket: str) -> Path:
        return self.leases_dir / f"{ticket}.cancel.json"

    def _next_sequence(self) -> int:
        seq_path = self.root / "sequence"
        try:
            raw = seq_path.read_text(encoding="utf-8").strip()
            cur = int(raw) if raw.isdigit() else 0
        except OSError:
            cur = 0
        nxt = cur + 1
        fd, tmp = tempfile.mkstemp(prefix=".seq-", dir=str(self.root))
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as f:
                f.write(f"{nxt}\n")
                f.flush()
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
        for old in sorted(self.receipts_dir.glob("*.json"))[:-MAX_HISTORY]:
            old.unlink(missing_ok=True)

    def write_receipt(self, receipt: dict) -> None:
        with self.locked():
            self._write_receipt_unlocked(receipt)

    def _scan_leases_unlocked(self) -> list[dict]:
        """Return live leases (fail closed on malformed live state); clean up retired leases."""
        live: list[dict] = []
        for path in sorted(self.leases_dir.glob("*.lease")):
            ticket = path.stem
            meta_path = self._meta_path(ticket)
            stale: dict | None = None
            try:
                with path.open("r+", encoding="utf-8") as f:
                    try:
                        fcntl.flock(f.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
                    except BlockingIOError:
                        live.append(_read_live_meta(meta_path, ticket))
                    else:
                        stale = _read_json(meta_path) or {"ticket": ticket, "task": "unknown"}
                        fcntl.flock(f.fileno(), fcntl.LOCK_UN)
            except FileNotFoundError:
                continue
            if stale is not None:
                path.unlink(missing_ok=True)
                meta_path.unlink(missing_ok=True)
                cm = self._cancel_path(ticket)
                cinfo = _read_json(cm) if cm.exists() else {}
                cm.unlink(missing_ok=True)
                state = "cancelled" if cinfo else "abandoned"
                self._write_receipt_unlocked({
                    "ticket": stale.get("ticket", ticket),
                    "task": stale.get("task", "unknown"),
                    "checkout": stale.get("checkout", ""),
                    "state": state,
                    "exit_code": -9 if state == "abandoned" else 130,
                    "reason": cinfo.get("reason", "owner process exited without releasing lease"),
                    "workers_granted": stale.get("workers_granted", 0),
                    "queued_at": stale.get("queued_at"),
                    "started_at": stale.get("started_at"),
                    "finished_at": time.time(),
                    "pid": stale.get("pid"),
                })
        live.sort(key=lambda e: e.get("ticket", ""))
        return live

    def _explain_blocker(self, cand: dict, entries: list[dict], pressure: dict) -> dict | None:
        running = [e for e in entries if e.get("state") == "running"]
        older = [e for e in entries if e.get("state") == "queued" and e.get("ticket", "") < cand.get("ticket", "")]
        for active in running:
            if checkout_lock_conflicts(cand, active):
                return {"kind": "checkout_lock", "holder": active["ticket"], "holder_task": active.get("task"),
                        "reason": f"waiting for {active.get('task')} ({active['ticket']}) in same checkout"}
        for prior in older:
            if checkout_lock_conflicts(cand, prior):
                return {"kind": "checkout_lock_fifo", "ahead": prior["ticket"], "ahead_task": prior.get("task"),
                        "reason": f"queued behind {prior.get('task')} ({prior['ticket']}) in same checkout"}
        req = max(1, int(cand.get("workers_min", 1)))
        avail = pressure["available_workers"]
        if avail < req:
            return {"kind": "workers", "available_workers": avail, "required_workers": req,
                    "effective_workers": pressure["effective_workers"],
                    "pressure_limited": pressure["pressure_limited"],
                    "reason": f"waiting for worker budget ({avail}/{pressure['effective_workers']} available, need {req})"}
        for prior in older:
            if not any(checkout_lock_conflicts(prior, a) for a in running):
                return {"kind": "fifo", "ahead": prior["ticket"], "ahead_task": prior.get("task"),
                        "reason": f"queued behind {prior.get('task')} ({prior['ticket']})"}
        return None

    def status(self) -> dict:
        with self.locked():
            entries = self._scan_leases_unlocked()
            reserved = sum(int(e.get("workers_granted", 0)) for e in entries if e.get("state") == "running")
            p = sample_host_pressure(reserved_workers=reserved, env=self.env)
            active = [e for e in entries if e.get("state") == "running"]
            waiting = [{**e, "blocker": self._explain_blocker(e, entries, p)} for e in entries if e.get("state") == "queued"]
            receipts = [d for path in sorted(self.receipts_dir.glob("*.json"))[-16:] if (d := _read_json(path))]
            cancels = _read_json(self.cancellations_path).get("cancellations", [])[-16:]
            return {
                "state_dir": str(self.root),
                "host": {"mode": p["host_mode"], "cpus": p["cpus"], "load_1m": p["load_1m"],
                         "memory_total_mib": p["memory_total_mib"], "memory_available_mib": p["memory_available_mib"]},
                "capacity": {k: p[k] for k in ("base_workers", "effective_workers", "reserved_workers",
                                               "available_workers", "pressure_limited", "pressure_reasons")},
                "active": active, "waiting": waiting,
                "recent_receipts": receipts, "recent_cancellations": cancels,
            }

    @staticmethod
    def _signal_child_group(child_pid: int | None, child_id: str | None, signum: int) -> bool:
        if not child_pid or not pid_matches_identity(child_pid, child_id):
            return False
        for fn in (os.killpg, os.kill):
            try:
                fn(int(child_pid), signum)
                return True
            except OSError:
                continue
        return False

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
                "ticket": target["ticket"], "task": target.get("task"), "checkout": target.get("checkout"),
                "state_at_cancel": target.get("state"), "reason": reason.strip(),
                "cancelled_at": time.time(), "cancelled_by_pid": os.getpid(),
            }
            _atomic_write_json(self._cancel_path(target["ticket"]), record)
            hist = _read_json(self.cancellations_path).get("cancellations", [])
            hist = [i for i in (hist if isinstance(hist, list) else []) if isinstance(i, dict)][-(MAX_HISTORY - 1):]
            hist.append(record)
            _atomic_write_json(self.cancellations_path, {"cancellations": hist})

        pid, owner_id = target.get("pid"), target.get("owner_identity")
        child_pid, child_id = target.get("child_pid"), target.get("child_identity")
        owner_sig = child_sig = False
        if pid_matches_identity(pid, owner_id):
            try:
                os.kill(int(pid), signal.SIGTERM)
                owner_sig = True
            except ProcessLookupError:
                pass
        else:
            child_sig = self._signal_child_group(child_pid, child_id, signal.SIGTERM)

        released = self._await_release(target["ticket"], CANCEL_GRACE if (owner_sig or child_sig) else 1.0)
        escalated = False
        if not released:
            escalated = True
            self._signal_child_group(child_pid, child_id, signal.SIGKILL)
            if pid_matches_identity(pid, owner_id):
                try:
                    os.kill(int(pid), signal.SIGKILL)
                except ProcessLookupError:
                    pass
            released = self._await_release(target["ticket"], KILL_GRACE)
        return {**record, "owner_signalled": owner_sig, "child_signalled": child_sig,
                "escalated_sigkill": escalated, "released": released}

    def _await_release(self, ticket: str, timeout: float) -> bool:
        deadline = time.monotonic() + timeout
        while True:
            with self.locked():
                if all(e.get("ticket") != ticket for e in self._scan_leases_unlocked()):
                    return True
            if time.monotonic() >= deadline:
                return False
            time.sleep(0.1)


class Lease:
    """Context-managed admission lease for one scheduled task invocation."""

    def __init__(self, queue: Queue, task: str, checkout: Path, *,
                 checkout_lock: str = "shared", workers_requested: int | None = None, workers_min: int = 1):
        self.queue = queue
        self.task = task
        self.checkout = str(checkout.resolve())
        self.checkout_lock = checkout_lock
        self.workers_requested = workers_requested
        self.workers_min = max(1, workers_min)
        self.path: Path | None = None
        self.meta_path: Path | None = None
        self.handle = None
        self.entry: dict = {}
        self._interrupted_signal: int | None = None
        self._child_proc: subprocess.Popen | None = None

    def lease_fd(self) -> int:
        if self.handle is None:
            raise RuntimeError("lease file descriptor is not open")
        return self.handle.fileno()

    def _write_meta_unlocked(self) -> None:
        if self.meta_path is not None:
            _atomic_write_json(self.meta_path, self.entry)

    def __enter__(self) -> "Lease":
        with self.queue.locked():
            self.queue._scan_leases_unlocked()
            ticket = f"{self.queue._next_sequence():020d}-{uuid.uuid4().hex[:8]}"
            base = sample_host_pressure(env=self.queue.env)["base_workers"]
            req = max(1, min(base if self.workers_requested is None else self.workers_requested, base))
            self.entry = {
                "ticket": ticket, "task": self.task, "checkout": self.checkout,
                "checkout_lock": self.checkout_lock, "state": "queued",
                "workers_requested": req, "workers_min": min(self.workers_min, req),
                "workers_granted": 0, "pid": os.getpid(),
                "owner_identity": process_identity(os.getpid()), "queued_at": time.time(),
            }
            self.path = self.queue._lease_path(ticket)
            self.meta_path = self.queue._meta_path(ticket)
            self._write_meta_unlocked()
            self.handle = self.path.open("x+", encoding="utf-8")
            fcntl.flock(self.handle.fileno(), fcntl.LOCK_EX)
        return self

    def wait_for_admission(self) -> int:
        last_notice, last_reason = 0.0, None
        while True:
            if self._interrupted_signal is not None:
                raise InterruptedError(f"interrupted by signal {self._interrupted_signal}")
            with self.queue.locked():
                entries = self.queue._scan_leases_unlocked()
                reserved = sum(int(e.get("workers_granted", 0)) for e in entries if e.get("state") == "running")
                p = sample_host_pressure(reserved_workers=reserved, env=self.queue.env)
                blocker = self.queue._explain_blocker(self.entry, entries, p)
                if blocker is None:
                    grant = max(self.entry["workers_min"], min(self.entry["workers_requested"], p["available_workers"]))
                    self.entry.update(state="running", workers_granted=grant, started_at=time.time())
                    self.entry.pop("blocker", None)
                    self._write_meta_unlocked()
                    return grant
                self.entry["blocker"] = blocker
                self._write_meta_unlocked()
                now, reason = time.monotonic(), blocker.get("reason")
                if reason != last_reason or (now - last_notice) >= NOTICE_INTERVAL:
                    print(f"snib task: queued ({self.entry['ticket']}): {reason}", file=sys.stderr, flush=True)
                    last_notice, last_reason = now, reason
            time.sleep(POLL_SECONDS)

    def set_child(self, proc: subprocess.Popen | None) -> None:
        self._child_proc = proc
        with self.queue.locked():
            if proc is None:
                self.entry.pop("child_pid", None)
                self.entry.pop("child_identity", None)
            else:
                self.entry["child_pid"] = proc.pid
                self.entry["child_identity"] = process_identity(proc.pid)
            self._write_meta_unlocked()

    def terminate_child(self) -> None:
        proc = self._child_proc
        if proc is None or proc.poll() is not None:
            return
        for fn in (lambda: os.killpg(proc.pid, signal.SIGTERM), proc.terminate):
            try:
                fn()
                break
            except OSError:
                continue
        deadline = time.monotonic() + 5.0
        while proc.poll() is None and time.monotonic() < deadline:
            time.sleep(0.05)
        if proc.poll() is None:
            for fn in (lambda: os.killpg(proc.pid, signal.SIGKILL), proc.kill):
                try:
                    fn()
                    break
                except OSError:
                    continue
            try:
                proc.wait(timeout=3.0)
            except subprocess.TimeoutExpired:
                pass

    def finalize(self, state: str, exit_code: int, reason: str | None = None) -> dict:
        finished = time.time()
        started = self.entry.get("started_at")
        cm = self.queue._cancel_path(self.entry["ticket"])
        if cm.exists():
            state = "cancelled"
            reason = _read_json(cm).get("reason") or "cancelled"
        receipt = {
            "ticket": self.entry.get("ticket"), "task": self.entry.get("task"),
            "checkout": self.entry.get("checkout"), "state": state, "exit_code": exit_code,
            "workers_granted": self.entry.get("workers_granted", 0),
            "queued_at": self.entry.get("queued_at"), "started_at": started, "finished_at": finished,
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
            ticket = self.entry.get("ticket", "")
            with self.queue.locked():
                if self.path is not None:
                    self.path.unlink(missing_ok=True)
                if self.meta_path is not None:
                    self.meta_path.unlink(missing_ok=True)
                if ticket:
                    self.queue._cancel_path(ticket).unlink(missing_ok=True)
                if self.handle is not None:
                    try:
                        fcntl.flock(self.handle.fileno(), fcntl.LOCK_UN)
                    except OSError:
                        pass
                    self.handle.close()
                    self.handle = None


@contextlib.contextmanager
def scheduled_lease(queue: Queue, task: str, checkout: Path, *,
                    checkout_lock: str = "shared", workers_requested: int | None = None, workers_min: int = 1):
    lease = Lease(queue, task, checkout, checkout_lock=checkout_lock,
                  workers_requested=workers_requested, workers_min=workers_min)
    prev_int, prev_term = signal.getsignal(signal.SIGINT), signal.getsignal(signal.SIGTERM)

    def _on_signal(signum, _frame):
        lease._interrupted_signal = signum
        lease.terminate_child()
        raise InterruptedError(f"received signal {signum}")

    with lease:
        signal.signal(signal.SIGINT, _on_signal)
        signal.signal(signal.SIGTERM, _on_signal)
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
