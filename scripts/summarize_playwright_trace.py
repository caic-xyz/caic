#!/usr/bin/env python3
"""Summarize Playwright failures and correlate cleanup errors with server logs."""

import argparse
import json
import re
import sys
import zipfile
from collections import deque
from collections.abc import Iterator
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

ANSI = re.compile(r"\x1b\[[0-9;]*m")
CLEANUP_TASK = re.compile(r"^(?:(?:Aggregate)?Error: )?Task cleanup failed for ([A-Z0-9]+) \(last state ", re.MULTILINE)
LOG_TASK = re.compile(r"\btask=([A-Z0-9]+)\b")
ERROR_LINES = 6
TASK_LOG_LIMIT = 20
TASK_LIMIT = 8
API_PATH_LIMIT = 20
RECENT_CALLS = 5
TRACE_SUFFIXES = (".trace", ".network")
DYNAMIC_RESOURCE_TYPES = frozenset({"", "eventsource", "fetch", "xhr"})
STATIC_PREFIXES = ("/assets/", "/logos/")
STATIC_SUFFIXES = (".avif", ".css", ".html", ".ico", ".jpg", ".js", ".png", ".svg", ".wasm", ".webp", ".woff", ".woff2")


@dataclass
class Request:
    time: float
    method: str
    url: str
    status: int
    duration_ms: float
    resource_type: str
    failure: str

    def noteworthy(self) -> bool:
        """Report documents, failures, and error statuses only; assets are noise."""
        return self.resource_type == "document" or self.status <= 0 or self.status >= 400 or bool(self.failure)

    def dynamic_path(self) -> str:
        """Return the URL path for non-asset API or stream requests, else empty."""
        if self.resource_type not in DYNAMIC_RESOURCE_TYPES:
            return ""
        path = urlsplit(self.url).path
        if not path or path.startswith(STATIC_PREFIXES) or path.endswith(STATIC_SUFFIXES):
            return ""
        return path


@dataclass
class Console:
    time: float
    level: str
    text: str
    location: str


@dataclass
class Log:
    time: float
    message: str


@dataclass
class Page:
    page_id: str
    browser: str
    url: str = ""
    start: float = 0.0
    requests: list[Request] = field(default_factory=list)
    console: list[Console] = field(default_factory=list)
    logs: list[Log] = field(default_factory=list)


def trace_files(path: Path) -> Iterator[tuple[str, bytes]]:
    """Yield each trace member of an archive or an unzipped trace directory."""
    if path.is_dir():
        for member in sorted(path.iterdir()):
            if member.name.endswith(TRACE_SUFFIXES):
                yield member.name, member.read_bytes()
        return
    with zipfile.ZipFile(path) as archive:
        for name in sorted(archive.namelist()):
            if name.endswith(TRACE_SUFFIXES):
                yield name, archive.read(name)


def events(source: bytes) -> Iterator[dict[str, Any]]:
    """Decode newline-delimited trace events, keeping only object records."""
    for line in source.splitlines():
        if not line.strip():
            continue
        event = json.loads(line)
        if isinstance(event, dict):
            yield event


def group_traces(files: Iterator[tuple[str, bytes]]) -> tuple[str, dict[str, Page], set[str]]:
    """Return the first error, pages keyed by id, and tasks that failed cleanup."""
    error = ""
    pages: dict[str, Page] = {}
    failed_tasks: set[str] = set()
    for name, source in files:
        if Path(name).name == "test.trace":
            for event in events(source):
                if event.get("type") == "error":
                    message = ANSI.sub("", str(event.get("message", "")))
                    error = error or message
                    failed_tasks.update(CLEANUP_TASK.findall(message))
            continue
        browser = ""
        page_id = ""
        logs: list[Log] = []
        console: list[Console] = []
        for event in events(source):
            match event.get("type"):
                case "context-options":
                    browser = event.get("browserName") or browser
                case "event":
                    if event.get("method") == "page":
                        page_id = event.get("params", {}).get("pageId", page_id)
                case "log":
                    logs.append(Log(time=float(event["time"]), message=event.get("message", "")))
                case "console":
                    location = event.get("location") or {}
                    console.append(
                        Console(
                            time=float(event["time"]),
                            level=event.get("messageType", ""),
                            text=event.get("text", ""),
                            location=location.get("url", ""),
                        )
                    )
        requests, page_id = network_requests(source, page_id) if name.endswith(".network") else ([], page_id)
        if not page_id:
            # Contexts without a page hold API requests; the owning page logs them.
            continue
        page = pages.setdefault(page_id, Page(page_id=page_id, browser=browser))
        page.browser = browser or page.browser
        page.requests.extend(requests)
        page.console.extend(console)
        page.logs.extend(logs)
    for page in pages.values():
        times = [
            t
            for t in (*(r.time for r in page.requests), *(c.time for c in page.console), *(lv.time for lv in page.logs))
            if t
        ]
        page.start = min(times) if times else 0.0
        documents = [r for r in page.requests if r.resource_type == "document"]
        if documents:
            page.url = documents[0].url
    return error, pages, failed_tasks


def network_requests(source: bytes, page_id: str) -> tuple[list[Request], str]:
    """Decode the HAR-style network log, returning its requests and page id."""
    requests: list[Request] = []
    for event in events(source):
        if event.get("type") != "resource-snapshot":
            continue
        snapshot = event["snapshot"]
        request = snapshot.get("request") or {}
        response = snapshot.get("response") or {}
        time = float(snapshot.get("_monotonicTime") or 0.0)
        page_id = snapshot.get("pageref") or page_id
        duration = snapshot.get("time")
        requests.append(
            Request(
                time=time,
                method=request.get("method", ""),
                url=request.get("url", ""),
                status=int(response.get("status") or 0),
                duration_ms=float(duration) if isinstance(duration, (int, float)) and duration >= 0 else -1.0,
                resource_type=snapshot.get("_resourceType", ""),
                failure=str(snapshot.get("_failureText") or ""),
            )
        )
    return requests, page_id


def _offset(time: float, start: float) -> str:
    """Render a millisecond trace timestamp as seconds since the page started."""
    return f"{(time - start) / 1000:+8.3f}s"


def describe_request(request: Request) -> str:
    """Render one request as a status, duration, and failure detail."""
    if request.status > 0:
        status = f"{request.status}"
        detail = f" {request.duration_ms:.0f}ms" if request.duration_ms >= 0 else ""
    else:
        status = "no response"
        detail = ""
    if request.failure:
        detail += f" {request.failure}"
    return f"{request.method} {request.url} -> {status}{detail}"


def format_request_summary(page: Page) -> list[str]:
    """Summarize dynamic request counts and recent timestamps per method and path."""
    groups: dict[tuple[str, str], list[Request]] = {}
    for req in page.requests:
        path = req.dynamic_path()
        if path:
            groups.setdefault((req.method, path), []).append(req)
    lines: list[str] = []
    for (method, path), calls in list(groups.items())[:API_PATH_LIMIT]:
        ordered = sorted(calls, key=lambda r: r.time)
        recent = ordered[-RECENT_CALLS:]
        parts = [f"{_offset(r.time, page.start).strip()} {r.status if r.status > 0 else 'no-resp'}" for r in recent]
        prefix = "… " if len(ordered) > len(recent) else ""
        lines.append(f"    {method} {path} x{len(ordered)} ({prefix}{', '.join(parts)})")
    omitted = len(groups) - API_PATH_LIMIT
    if omitted > 0:
        lines.append(f"    {omitted} more paths omitted")
    return lines


def report(path: Path, log_limit: int) -> set[str]:
    """Print the summary of one trace archive and return failed cleanup task ids."""
    error, pages, failed_tasks = group_traces(trace_files(path))
    if not pages and not error:
        print(f"{path}: no trace members", file=sys.stderr)
        return failed_tasks
    print(f"=== {path}")
    if error:
        if "browserType.launch" in error and re.search(
            r"FATAL:[^\n]*\bextensions/|(?:failed to|cannot|unable to) initialize extensions"
            r"|extensions? initialization failed",
            error,
            re.IGNORECASE,
        ):
            print(
                "environment: Chromium failed during extension initialization, before product assertions. "
                "The sandbox must permit Playwright Chromium to start with its extension support. "
                "Verify the pinned browser and OS dependencies with "
                "`pnpm exec playwright install --with-deps chromium`; see DEV.md."
            )
        for line in [line for line in error.splitlines() if line.strip()][:ERROR_LINES]:
            print(f"error: {line}")
    if failed_tasks:
        task_ids = ", ".join(sorted(failed_tasks)[:TASK_LIMIT])
        omitted = len(failed_tasks) - TASK_LIMIT
        if omitted > 0:
            task_ids += f" ({omitted} more)"
        print(f"failed cleanup tasks: {task_ids}")
    for page in sorted(pages.values(), key=lambda p: p.start):
        header = f"page {page.page_id} ({page.browser or 'unknown'})"
        print(f"{header} {page.url}".rstrip())
        entries = [(r.time, "request", describe_request(r)) for r in page.requests if r.noteworthy()]
        entries.extend(
            (c.time, c.level or "console", f"{c.text} ({c.location})" if c.location else c.text) for c in page.console
        )
        for time, kind, text in sorted(entries):
            print(f"  {_offset(time, page.start)}  {kind:7s}  {text}")
        request_summary = format_request_summary(page)
        if request_summary:
            print("  requests:")
            for line in request_summary:
                print(line)
        shown = page.logs[-log_limit:] if log_limit else []
        if shown:
            print("  logs:")
            if len(page.logs) > len(shown):
                print(f"  {_offset(shown[0].time, page.start)}  {len(page.logs) - len(shown)} earlier lines omitted")
            for log in shown:
                print(f"  {_offset(log.time, page.start)}           {log.message}")
    return failed_tasks


def report_task_logs(path: Path, task_ids: set[str]) -> None:
    """Stream the server log and print a bounded tail for each failed task."""
    lines_by_task: dict[str, deque[str]] = {
        task_id: deque(maxlen=TASK_LOG_LIMIT) for task_id in sorted(task_ids)[:TASK_LIMIT]
    }
    with path.open(encoding="utf-8", errors="replace") as log:
        for line in log:
            match = LOG_TASK.search(line)
            if match and match[1] in lines_by_task:
                lines_by_task[match[1]].append(line.rstrip())
    print(f"=== Fake server log ({path}), last {TASK_LOG_LIMIT} lines per failed cleanup task ===")
    for task_id, lines in lines_by_task.items():
        print(f"task {task_id}")
        print("\n".join(lines) if lines else "  no matching server log lines")
    omitted = len(task_ids) - len(lines_by_task)
    if omitted:
        print(f"{omitted} additional task(s) omitted")


def collect_archives(paths: list[str]) -> list[Path]:
    """Resolve files, trace directories, and directories holding trace archives."""
    archives: list[Path] = []
    for raw in paths:
        path = Path(raw)
        if path.is_dir() and (path / "test.trace").is_file():
            archives.append(path)
        elif path.is_dir():
            archives.extend(sorted(path.glob("**/trace.zip")))
        else:
            archives.append(path)
    return archives


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "paths",
        nargs="+",
        metavar="PATH",
        help="trace.zip, an unzipped trace directory, or a directory holding trace.zip archives",
    )
    parser.add_argument(
        "--logs", type=int, default=200, metavar="N", help="maximum log lines per page, 0 to disable (default: 200)"
    )
    parser.add_argument("--server-log", type=Path, help="fake server log for failed cleanup tasks")
    args = parser.parse_args()
    if args.logs < 0:
        parser.error("--logs must not be negative")
    archives = collect_archives(args.paths)
    if not archives:
        print("no Playwright trace found", file=sys.stderr)
        return 1
    task_ids: set[str] = set()
    for archive in archives:
        task_ids.update(report(archive, args.logs))
    if task_ids and args.server_log is not None:
        try:
            report_task_logs(args.server_log, task_ids)
        except OSError as error:
            print(f"cannot read fake server log: {error}", file=sys.stderr)
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
