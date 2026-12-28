#!/usr/bin/env python3
"""Standalone verification and task runner for snib.

Shared between local development and GitHub Actions CI.
"""

from __future__ import annotations

import json
import os
from pathlib import Path
import platform
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile

SCRIPT_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import snib_scheduler as sched

GO_ISOLATED_TOOLS = (
    "go", "gofmt", "sh", "bash", "env", "dirname", "basename", "cat", "cp",
    "rm", "mv", "mkdir", "mktemp", "uname", "git", "cc", "gcc", "clang",
    "ld", "ar", "nm",
)
TS_ISOLATED_TOOLS = (
    "node", "npm", "npx", "sh", "bash", "env", "dirname", "basename", "cat",
    "cp", "rm", "mv", "mkdir", "mktemp", "uname",
)

VERSION_SOURCE_FILES = (
    "ts/src/go-evidence.ts",
    "ts/src/exporter.ts",
    "tsfacts/tsfacts.go",
    "cmd/snib-facts/main.go",
)

CONSUMER_VERIFY_TS = """\
import assert from "node:assert/strict";
import { enrolled, expectViolation, fixture, invariant, open } from "@paintedwolf/snib";

const tabs = invariant({
  name: "tabs-registered",
  claim: "Each declared tab appears exactly once in the menu, and the menu has no other entry.",
  anchors: ["tabs.yaml", "menu.json"],
  async check(r) {
    r.exactCoverage(
      "menu",
      { name: "tabs", items: await r.data.values("tabs.yaml", "tabs[*]") },
      { name: "menu", items: await r.data.values("menu.json", "ids[*]") },
    );
  },
});

const snib = await open({ root: "fixtures/complete" });
try {
  await snib.assert(tabs);
} finally {
  await snib.close();
}

const missing = await fixture(tabs, "fixtures/missing");
expectViolation(missing, { call: "menu", finding: "only_in_declared", key: "editor", file: "tabs.yaml", line: 3, column: 5 });

const extra = await fixture(tabs, "fixtures/extra");
expectViolation(extra, { call: "menu", finding: "only_in_registered", key: "search", file: "menu.json", line: 5, column: 5 });

const repeated = await fixture(tabs, "fixtures/repeated");
expectViolation(repeated, { call: "menu", finding: "duplicate_in_registered", key: "editor", file: "menu.json", line: 5, column: 5 });
assert.deepEqual(repeated.findings[0]?.evidence, [{ file: "menu.json", line: 4, column: 5 }]);

enrolled([tabs], [missing, extra, repeated]);
"""


class TaskFailure(RuntimeError):
    def __init__(self, message: str, exit_code: int = 1):
        super().__init__(message)
        self.exit_code = exit_code


class ExecutionContext:
    def __init__(self, root: Path, lease: sched.Lease, workers: int, extra_args: list[str]):
        self.root = root
        self.lease = lease
        self.workers = max(1, workers)
        self.extra_args = extra_args
        self.base_env = sched.foreground_git_environment(dict(os.environ))
        self.base_env["SNIB_TASK_WORKERS"] = str(self.workers)
        self.base_env["SNIB_TASK_TICKET"] = str(lease.entry.get("ticket", ""))
        self.base_env["GOMAXPROCS"] = str(self.workers)

    def run(
        self,
        cmd: list[str],
        *,
        cwd: Path | None = None,
        env: dict[str, str] | None = None,
        capture: bool = False,
    ) -> subprocess.CompletedProcess:
        run_env = self.base_env if env is None else env
        proc = subprocess.Popen(
            cmd,
            cwd=str(cwd or self.root),
            env=run_env,
            start_new_session=True,
            close_fds=True,
            stdout=subprocess.PIPE if capture else None,
            stderr=subprocess.PIPE if capture else None,
            text=True,
        )
        self.lease.set_child(proc)
        try:
            stdout, stderr = proc.communicate()
        finally:
            self.lease.set_child(None)
        return subprocess.CompletedProcess(cmd, proc.returncode, stdout, stderr)

    def check_run(
        self,
        cmd: list[str],
        *,
        cwd: Path | None = None,
        env: dict[str, str] | None = None,
    ) -> None:
        result = self.run(cmd, cwd=cwd, env=env, capture=False)
        if result.returncode != 0:
            raise TaskFailure(f"command failed ({result.returncode}): {shlex.join(cmd)}", result.returncode)


def require_tools(tools: tuple[str, ...], env: dict[str, str] | None = None) -> None:
    search_path = (env or os.environ).get("PATH", "")
    missing = [tool for tool in tools if shutil.which(tool, path=search_path) is None]
    if missing:
        raise TaskFailure(
            f"missing prerequisite(s) in PATH: {', '.join(missing)}",
            exit_code=2,
        )


def require_ts_deps(root: Path) -> None:
    if not (root / "ts" / "node_modules").is_dir():
        raise TaskFailure(
            "TypeScript dependencies are not installed in ts/node_modules; run ./task setup:ts first",
            exit_code=2,
        )


def build_isolated_path(tools: tuple[str, ...], forbidden: str, base_path: str) -> tuple[str, str]:
    """Create a temporary PATH directory containing only `tools`, proving `forbidden` is absent."""
    tmp_bin = tempfile.mkdtemp(prefix="snib-clean-path-")
    for tool in tools:
        found = shutil.which(tool, path=base_path)
        if found:
            link = Path(tmp_bin) / tool
            if not link.exists():
                os.symlink(found, link)
    if shutil.which(forbidden, path=tmp_bin) is not None:
        shutil.rmtree(tmp_bin, ignore_errors=True)
        raise TaskFailure(f"{forbidden} unexpectedly present in isolated PATH", exit_code=1)
    return tmp_bin, tmp_bin


def _offline_go_env(ctx: ExecutionContext, clean_path: str | None = None) -> dict[str, str]:
    env = dict(ctx.base_env)
    env["GOPROXY"] = "off"
    env["GOSUMDB"] = "off"
    if clean_path is not None:
        env["PATH"] = clean_path
    return env


def _offline_ts_env(ctx: ExecutionContext, clean_path: str | None = None, expect_no_go: bool = False) -> dict[str, str]:
    env = dict(ctx.base_env)
    env["npm_config_offline"] = "true"
    if clean_path is not None:
        env["PATH"] = clean_path
    if expect_no_go:
        env["SNIB_EXPECT_NO_GO"] = "1"
    return env


def _vitest_workers(workers: int) -> str:
    return str(max(1, min(4, workers)))


# --- Setup tasks (online dependency priming, separate from offline verification) ---

def task_setup_go(ctx: ExecutionContext) -> None:
    require_tools(("go",), ctx.base_env)
    ctx.check_run(["go", "mod", "download"])


def task_setup_ts(ctx: ExecutionContext) -> None:
    require_tools(("node", "npm"), ctx.base_env)
    ctx.check_run(["npm", "ci"], cwd=ctx.root / "ts")


def task_setup(ctx: ExecutionContext) -> None:
    task_setup_go(ctx)
    task_setup_ts(ctx)


# --- Focused Go tasks (runnable with Node absent) ---

def task_go_fmt(ctx: ExecutionContext) -> None:
    require_tools(("gofmt",), ctx.base_env)
    result = ctx.run(["gofmt", "-l", "."], capture=True)
    if result.returncode != 0:
        if result.stderr:
            sys.stderr.write(result.stderr)
        raise TaskFailure(f"gofmt failed ({result.returncode})", result.returncode)
    unformatted = [line for line in (result.stdout or "").splitlines() if line.strip()]
    if unformatted:
        sys.stderr.write("Unformatted Go files:\n" + "\n".join(unformatted) + "\n")
        raise TaskFailure("gofmt check failed", exit_code=1)


def task_go_vet(ctx: ExecutionContext) -> None:
    require_tools(("go",), ctx.base_env)
    env = _offline_go_env(ctx)
    targets = ctx.extra_args or ["./..."]
    ctx.check_run(["go", "vet", *targets], env=env)


def task_go_test(ctx: ExecutionContext) -> None:
    require_tools(("go",), ctx.base_env)
    tmp_bin, clean_path = build_isolated_path(GO_ISOLATED_TOOLS, "node", ctx.base_env.get("PATH", ""))
    try:
        env = _offline_go_env(ctx, clean_path=clean_path)
        targets = ctx.extra_args or ["./..."]
        ctx.check_run(
            ["go", "test", "-race", "-count=1", f"-p={ctx.workers}", *targets],
            env=env,
        )
    finally:
        shutil.rmtree(tmp_bin, ignore_errors=True)


def task_go_isolated(ctx: ExecutionContext) -> None:
    if ctx.extra_args:
        raise TaskFailure("go:isolated does not accept extra arguments after --", exit_code=2)
    task_go_fmt(ctx)
    task_go_vet(ctx)
    task_go_test(ctx)


# --- Focused TypeScript tasks (runnable with Go absent) ---

def task_ts_typecheck(ctx: ExecutionContext) -> None:
    require_tools(("node", "npm"), ctx.base_env)
    require_ts_deps(ctx.root)
    tmp_bin, clean_path = build_isolated_path(TS_ISOLATED_TOOLS, "go", ctx.base_env.get("PATH", ""))
    try:
        env = _offline_ts_env(ctx, clean_path=clean_path)
        ctx.check_run(["npm", "run", "typecheck"], cwd=ctx.root / "ts", env=env)
    finally:
        shutil.rmtree(tmp_bin, ignore_errors=True)


def task_ts_test(ctx: ExecutionContext) -> None:
    require_tools(("node", "npm"), ctx.base_env)
    require_ts_deps(ctx.root)
    tmp_bin, clean_path = build_isolated_path(TS_ISOLATED_TOOLS, "go", ctx.base_env.get("PATH", ""))
    try:
        env = _offline_ts_env(ctx, clean_path=clean_path, expect_no_go=True)
        ctx.check_run(["npm", "test"], cwd=ctx.root / "ts", env=env)
    finally:
        shutil.rmtree(tmp_bin, ignore_errors=True)


def task_ts_vitest(ctx: ExecutionContext) -> None:
    require_tools(("node", "npm"), ctx.base_env)
    require_ts_deps(ctx.root)
    tmp_bin, clean_path = build_isolated_path(TS_ISOLATED_TOOLS, "go", ctx.base_env.get("PATH", ""))
    try:
        env = _offline_ts_env(ctx, clean_path=clean_path, expect_no_go=True)
        ctx.check_run(
            ["npm", "run", "test:vitest", "--", f"--maxWorkers={_vitest_workers(ctx.workers)}"],
            cwd=ctx.root / "ts",
            env=env,
        )
    finally:
        shutil.rmtree(tmp_bin, ignore_errors=True)


def task_ts_pack(ctx: ExecutionContext) -> None:
    require_tools(("node", "npm", "npx"), ctx.base_env)
    require_ts_deps(ctx.root)
    pkg_json_path = ctx.root / "ts" / "package.json"
    pkg_data = json.loads(pkg_json_path.read_text(encoding="utf-8"))
    pkg_version = pkg_data.get("version", "")
    if not pkg_version:
        raise TaskFailure("missing version in ts/package.json", exit_code=1)

    expected_token = f'"{pkg_version}"'
    for rel in VERSION_SOURCE_FILES:
        src_path = ctx.root / rel
        if not src_path.is_file():
            raise TaskFailure(f"missing versioned source file: {rel}", exit_code=1)
        if expected_token not in src_path.read_text(encoding="utf-8"):
            raise TaskFailure(
                f"release version mismatch in {rel} (expected {expected_token})",
                exit_code=1,
            )

    tmp_dir = Path(tempfile.mkdtemp(prefix="snib-pack-verify-"))
    try:
        pack_res = ctx.run(
            ["npm", "pack", "--silent", "--pack-destination", str(tmp_dir)],
            cwd=ctx.root / "ts",
            env=ctx.base_env,
            capture=True,
        )
        if pack_res.returncode != 0:
            if pack_res.stderr:
                sys.stderr.write(pack_res.stderr)
            raise TaskFailure(f"npm pack failed ({pack_res.returncode})", pack_res.returncode)
        tarball_name = (pack_res.stdout or "").strip().splitlines()[-1].strip()
        tarball_path = tmp_dir / tarball_name
        if not tarball_path.is_file():
            raise TaskFailure(f"packed tarball not found: {tarball_path}", exit_code=1)

        with tarfile.open(tarball_path, "r:gz") as tf:
            names = tf.getnames()
            if "package/LICENSE" not in names:
                raise TaskFailure("packed tarball is missing package/LICENSE", exit_code=1)

        shutil.copytree(ctx.root / "examples" / "fixtures", tmp_dir / "fixtures")
        ctx.check_run(["npm", "init", "-y"], cwd=tmp_dir, env=ctx.base_env)
        ctx.check_run(["npm", "pkg", "set", "type=module"], cwd=tmp_dir, env=ctx.base_env)

        install_cmd = ["npm", "install", "--prefer-offline", f"./{tarball_name}", "typescript@^6.0.3", "@types/node@^22.0.0"]
        if ctx.base_env.get("npm_config_offline", "").lower() in {"1", "true", "yes"}:
            install_cmd.insert(2, "--offline")
        ctx.check_run(install_cmd, cwd=tmp_dir, env=ctx.base_env)

        (tmp_dir / "tsconfig.json").write_text(
            json.dumps({
                "compilerOptions": {
                    "target": "ES2022",
                    "module": "NodeNext",
                    "moduleResolution": "NodeNext",
                    "strict": True,
                    "types": ["node"],
                    "noEmit": True,
                },
                "include": ["verify-examples.ts"],
            }) + "\n",
            encoding="utf-8",
        )
        (tmp_dir / "verify-examples.ts").write_text(CONSUMER_VERIFY_TS, encoding="utf-8")

        ctx.check_run(["npx", "tsc", "--noEmit"], cwd=tmp_dir, env=ctx.base_env)
        ctx.check_run(["npx", "tsc", "-p", "tsconfig.json", "--noEmit", "false"], cwd=tmp_dir, env=ctx.base_env)
        ctx.check_run(["node", "verify-examples.js"], cwd=tmp_dir, env=ctx.base_env)
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)


def task_ts_isolated(ctx: ExecutionContext) -> None:
    if ctx.extra_args:
        raise TaskFailure("ts:isolated does not accept extra arguments after --", exit_code=2)
    task_ts_typecheck(ctx)
    task_ts_test(ctx)
    task_ts_vitest(ctx)
    task_ts_pack(ctx)


# --- Exporter and cross-language tasks ---

def task_exporter_check(ctx: ExecutionContext) -> None:
    require_tools(("git", "node", "npm"), ctx.base_env)
    require_ts_deps(ctx.root)
    exporter = ctx.root / "tsfacts" / "exporter.mjs"
    ctx.check_run(["git", "ls-files", "--error-unmatch", "tsfacts/exporter.mjs"])
    original = exporter.read_bytes()
    try:
        ctx.check_run(["npm", "--prefix", "ts", "run", "build:exporter"])
        rebuilt = exporter.read_bytes()
        if rebuilt != original:
            diff = ctx.run(["git", "diff", "tsfacts/exporter.mjs"], capture=True)
            if diff.stdout:
                sys.stderr.write(diff.stdout)
            raise TaskFailure("tsfacts/exporter.mjs differs from rebuilt bundle", exit_code=1)
    finally:
        # Always restore the original bytes if rebuild diverged or failed so user files stay untouched.
        if exporter.exists() and exporter.read_bytes() != original:
            exporter.write_bytes(original)


def task_crosslang_go(ctx: ExecutionContext) -> None:
    require_tools(("go", "node"), ctx.base_env)
    env = _offline_go_env(ctx)
    env["npm_config_offline"] = "true"
    targets = ctx.extra_args or ["./..."]
    ctx.check_run(
        ["go", "test", "-tags=crosslang", "-race", "-count=1", f"-p={ctx.workers}", *targets],
        env=env,
    )


def task_crosslang_ts(ctx: ExecutionContext) -> None:
    require_tools(("go", "node", "npm"), ctx.base_env)
    require_ts_deps(ctx.root)
    env = _offline_ts_env(ctx)
    env["GOPROXY"] = "off"
    env["GOSUMDB"] = "off"
    ts_dir = ctx.root / "ts"
    vw = _vitest_workers(ctx.workers)
    ctx.check_run(["npm", "test"], cwd=ts_dir, env=env)
    ctx.check_run(["npm", "run", "test:vitest", "--", f"--maxWorkers={vw}"], cwd=ts_dir, env=env)
    ctx.check_run(["npm", "run", "test:crosslang"], cwd=ts_dir, env=env)
    ctx.check_run(["npm", "run", "test:vitest:crosslang", "--", f"--maxWorkers={vw}"], cwd=ts_dir, env=env)


def _can_sudo_unshare_net(env: dict[str, str]) -> bool:
    if platform.system() != "Linux":
        return False
    if not shutil.which("sudo", path=env.get("PATH", "")) or not shutil.which("unshare", path=env.get("PATH", "")):
        return False
    probe = subprocess.run(
        ["sudo", "-n", "unshare", "--net", "--", "true"],
        stdin=subprocess.DEVNULL,
        capture_output=True,
        env=env,
        timeout=10,
    )
    return probe.returncode == 0


def task_crosslang(ctx: ExecutionContext) -> None:
    if ctx.extra_args:
        raise TaskFailure("crosslang does not accept extra arguments after --", exit_code=2)
    require_tools(("go", "node", "npm", "git"), ctx.base_env)
    require_ts_deps(ctx.root)
    task_exporter_check(ctx)

    env = dict(ctx.base_env)
    env["GOPROXY"] = "off"
    env["GOSUMDB"] = "off"
    env["npm_config_offline"] = "true"

    net_mode = env.get("SNIB_TASK_NET_ISOLATE", "auto").strip().lower()
    if net_mode not in {"auto", "require", "off"}:
        raise TaskFailure("SNIB_TASK_NET_ISOLATE must be 'auto', 'require', or 'off'", exit_code=2)

    use_unshare = False
    if platform.system() == "Linux" and net_mode != "off":
        if _can_sudo_unshare_net(env):
            use_unshare = True
        elif net_mode == "require":
            raise TaskFailure(
                "SNIB_TASK_NET_ISOLATE=require set, but passwordless `sudo unshare --net` is unavailable",
                exit_code=2,
            )

    if use_unshare:
        user = env.get("USER") or os.environ.get("USER") or ""
        if not user:
            raise TaskFailure("USER environment variable is required for sudo unshare --net", exit_code=2)
        vw = _vitest_workers(ctx.workers)
        inner = (
            "set -euo pipefail\n"
            "echo 'Network interfaces inside namespace:'\n"
            "ip -brief link show\n"
            "if ip route show | grep -q .; then\n"
            "  echo 'Expected no network routes inside isolated namespace' >&2\n"
            "  exit 1\n"
            "fi\n"
            f"go test -tags=crosslang -race -count=1 -p={ctx.workers} ./...\n"
            "cd ts\n"
            "npm test\n"
            f"npm run test:vitest -- --maxWorkers={vw}\n"
            "npm run test:crosslang\n"
            f"npm run test:vitest:crosslang -- --maxWorkers={vw}\n"
        )
        print("snib task: enforcing Linux kernel network namespace isolation (sudo unshare --net)", flush=True)
        ctx.check_run(
            [
                "sudo", "-n", "unshare", "--net", "--",
                "sudo", "-E", "-u", user,
                "env",
                f"PATH={env.get('PATH', '')}",
                f"HOME={env.get('HOME', '')}",
                f"GOMAXPROCS={ctx.workers}",
                "GOPROXY=off",
                "GOSUMDB=off",
                "npm_config_offline=true",
                "bash", "-euo", "pipefail", "-c", inner,
            ],
            env=env,
        )
    else:
        print(
            "snib task: running offline cross-language suite with per-process env isolation "
            "(GOPROXY=off GOSUMDB=off npm_config_offline=true)",
            flush=True,
        )
        task_crosslang_go(ctx)
        task_crosslang_ts(ctx)


# --- DCO, self-test, and full verification ---

def task_dco(ctx: ExecutionContext) -> None:
    require_tools(("git",), ctx.base_env)
    if len(ctx.extra_args) > 1:
        raise TaskFailure("usage: ./task dco [-- <git-rev-range>]", exit_code=2)
    rev_range = ctx.extra_args[0] if ctx.extra_args else ctx.base_env.get("SNIB_DCO_RANGE", "HEAD~1..HEAD")
    rev_res = ctx.run(["git", "rev-list", rev_range], capture=True)
    if rev_res.returncode != 0:
        if rev_res.stderr:
            sys.stderr.write(rev_res.stderr)
        raise TaskFailure(f"git rev-list {rev_range} failed", rev_res.returncode)
    commits = [line.strip() for line in (rev_res.stdout or "").splitlines() if line.strip()]
    if not commits:
        raise TaskFailure(f"no commits found in range {rev_range}", exit_code=1)

    missing = []
    for sha in commits:
        body = ctx.run(["git", "log", "-1", "--format=%B", sha], capture=True)
        if body.returncode != 0:
            raise TaskFailure(f"git log failed for {sha}", body.returncode)
        has_dco = any(
            line.startswith("Signed-off-by: ") and " <" in line and line.endswith(">")
            for line in (body.stdout or "").splitlines()
        )
        if not has_dco:
            missing.append(sha)
    if missing:
        for sha in missing:
            sys.stderr.write(f"Missing Signed-off-by trailer on commit {sha}\n")
        raise TaskFailure(f"{len(missing)} commit(s) missing Signed-off-by trailer", exit_code=1)


def task_self_test(ctx: ExecutionContext) -> None:
    test_dir = ctx.root / "scripts" / "task_tests"
    if not test_dir.is_dir():
        raise TaskFailure(f"missing task test directory: {test_dir}", exit_code=1)
    ctx.check_run(
        [sys.executable, "-m", "unittest", "discover", "-s", str(test_dir), "-v"],
        env=ctx.base_env,
    )


def task_verify(ctx: ExecutionContext) -> None:
    if ctx.extra_args:
        raise TaskFailure("verify does not accept extra arguments after --", exit_code=2)
    task_go_isolated(ctx)
    task_ts_isolated(ctx)
    task_crosslang(ctx)
    task_self_test(ctx)


# Task catalog: (handler, checkout_lock, workers_requested, summary)
TASKS: dict[str, tuple] = {
    "setup:go": (task_setup_go, "shared", 2, "Prime Go module cache (online: go mod download)"),
    "setup:ts": (task_setup_ts, "exclusive", 2, "Install TypeScript dependencies (online: npm --prefix ts ci)"),
    "setup": (task_setup, "exclusive", 2, "Prime both Go and TypeScript dependencies (online)"),
    "go:fmt": (task_go_fmt, "shared", 1, "Check Go formatting (gofmt -l .)"),
    "go:vet": (task_go_vet, "shared", 2, "Run offline go vet (optional package args after --)"),
    "go:test": (task_go_test, "shared", None, "Run uncached offline go test -race with Node absent"),
    "go:isolated": (task_go_isolated, "shared", None, "Run full isolated Go lane (fmt, vet, race test with Node absent)"),
    "ts:typecheck": (task_ts_typecheck, "shared", 2, "Run TypeScript typecheck with Go absent"),
    "ts:test": (task_ts_test, "exclusive", 2, "Run node:test TypeScript suite offline with Go absent"),
    "ts:vitest": (task_ts_vitest, "exclusive", 2, "Run Vitest TypeScript suite offline with Go absent"),
    "ts:pack": (task_ts_pack, "exclusive", 2, "Verify version consistency, npm pack LICENSE, and consumer examples"),
    "ts:isolated": (task_ts_isolated, "exclusive", 2, "Run full isolated TypeScript lane (typecheck, both runners, pack)"),
    "exporter:check": (task_exporter_check, "exclusive", 2, "Verify committed tsfacts/exporter.mjs matches rebuilt bundle"),
    "crosslang:go": (task_crosslang_go, "shared", None, "Run offline Go crosslang race tests (both toolchains present)"),
    "crosslang:ts": (task_crosslang_ts, "exclusive", 2, "Run all 4 offline TypeScript test modes (both toolchains present)"),
    "crosslang": (task_crosslang, "exclusive", None, "Run exporter check + offline cross-language Go and 4-mode TS suite"),
    "dco": (task_dco, "shared", 1, "Verify Signed-off-by trailers (optional git range after --)"),
    "task:test": (task_self_test, "shared", 1, "Run bounded behavioral tests for ./task and the admission scheduler"),
    "verify": (task_verify, "exclusive", None, "Run full local verification (go:isolated, ts:isolated, crosslang, task:test)"),
}

CONTROL_HELP = (
    ("test:status", "Show host capacity, active/waiting tickets, recent receipts, and cancellations (JSON)"),
    ('test:cancel -- <ticket> --reason "<why>"', "Cancel one queued or running ticket by ID or unambiguous prefix"),
)


def print_help() -> None:
    lines = [
        "Usage: ./task <command> [-- <extra-args>...]",
        "",
        "Scheduler controls:",
    ]
    for name, desc in CONTROL_HELP:
        lines.append(f"  {name:<42} {desc}")
    lines.append("")
    lines.append("Tasks:")
    for name, (_, lock_mode, _, desc) in TASKS.items():
        lines.append(f"  {name:<18} [{lock_mode:<9}] {desc}")
    lines.extend([
        "",
        "Environment:",
        "  SNIB_TASK_STATE_DIR   Override cross-checkout scheduler state directory",
        "  SNIB_TASK_CAPACITY    Override worker capacity (positive integer)",
        "  SNIB_TASK_HOST        'shared' (default) or 'dedicated' (CI)",
        "  SNIB_TASK_NET_ISOLATE Linux crosslang network isolation: 'auto' (default), 'require', or 'off'",
        "  SNIB_DCO_RANGE        Default git revision range for ./task dco (default: HEAD~1..HEAD)",
    ])
    print("\n".join(lines))


def parse_cancel_args(args: list[str]) -> tuple[str, str]:
    ticket: str | None = None
    reason: str | None = None
    idx = 0
    while idx < len(args):
        arg = args[idx]
        if arg == "--":
            idx += 1
            continue
        if arg == "--reason":
            idx += 1
            if idx >= len(args) or not args[idx].strip():
                raise ValueError('usage: ./task test:cancel -- <ticket> --reason "<why>"')
            reason = args[idx]
        elif arg.startswith("--reason="):
            val = arg.split("=", 1)[1]
            if not val.strip():
                raise ValueError('usage: ./task test:cancel -- <ticket> --reason "<why>"')
            reason = val
        elif arg.startswith("-"):
            raise ValueError(f"unsupported option {arg!r}; usage: ./task test:cancel -- <ticket> --reason \"<why>\"")
        elif ticket is None:
            ticket = arg
        else:
            raise ValueError('cancel accepts exactly one ticket; usage: ./task test:cancel -- <ticket> --reason "<why>"')
        idx += 1
    if not ticket or not reason:
        raise ValueError('both <ticket> and --reason "<why>" are required; usage: ./task test:cancel -- <ticket> --reason "<why>"')
    return ticket, reason


def main(argv: list[str]) -> int:
    if not argv:
        print_help()
        print("\nsnib task: no command specified", file=sys.stderr)
        return 2

    cmd = argv[0]
    rest = argv[1:]

    if cmd in {"--help", "-h", "help", "--list", "-l"}:
        print_help()
        return 0

    if cmd == "test:status":
        if rest:
            print("snib task: test:status does not take arguments", file=sys.stderr)
            return 2
        try:
            queue = sched.Queue()
            print(json.dumps(queue.status(), indent=2, sort_keys=True))
            return 0
        except Exception as exc:
            print(f"snib task: status failed: {exc}", file=sys.stderr)
            return 1

    if cmd == "test:cancel":
        try:
            ticket, reason = parse_cancel_args(rest)
            queue = sched.Queue()
            result = queue.cancel(ticket, reason)
            print(json.dumps(result, indent=2, sort_keys=True))
            return 0 if result.get("released") else 2
        except Exception as exc:
            print(f"snib task: cancel failed: {exc}", file=sys.stderr)
            return 2

    if cmd not in TASKS:
        print(f"snib task: unknown command {cmd!r}; run ./task --help for supported commands", file=sys.stderr)
        return 2

    extra_args: list[str] = []
    if rest:
        if rest[0] == "--":
            extra_args = rest[1:]
        else:
            print(
                f"snib task: unexpected argument(s) {rest!r}; pass extra tool arguments after '--' or run ./task --help",
                file=sys.stderr,
            )
            return 2

    handler, checkout_lock, workers_requested, _ = TASKS[cmd]

    # Never fall back to unscheduled execution on scheduler error.
    try:
        queue = sched.Queue()
        sched.sample_host_pressure(env=queue.env)
    except Exception as exc:
        print(f"snib task: scheduler error (refusing unscheduled execution): {exc}", file=sys.stderr)
        return 2

    try:
        with sched.scheduled_lease(
            queue,
            cmd,
            REPO_ROOT,
            checkout_lock=checkout_lock,
            workers_requested=workers_requested,
        ) as (lease, workers):
            ctx = ExecutionContext(REPO_ROOT, lease, workers, extra_args)
            try:
                handler(ctx)
            except TaskFailure as exc:
                lease.finalize("failed", exc.exit_code, reason=str(exc))
                print(f"snib task: {cmd}: {exc}", file=sys.stderr)
                return exc.exit_code
            except InterruptedError as exc:
                lease.finalize("cancelled", 130, reason=str(exc))
                print(f"snib task: {cmd}: {exc}", file=sys.stderr)
                return 130
            except BaseException as exc:
                lease.finalize("failed", 1, reason=str(exc))
                print(f"snib task: {cmd}: unexpected error: {exc}", file=sys.stderr)
                return 1
            lease.finalize("passed", 0)
            return 0
    except InterruptedError as exc:
        # Interrupted while queued before admission.
        print(f"snib task: {cmd}: {exc}", file=sys.stderr)
        return 130
    except Exception as exc:
        print(f"snib task: scheduler error (refusing unscheduled execution): {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
