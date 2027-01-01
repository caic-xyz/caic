#!/usr/bin/env python3
"""Run caic development server with a temporary config directory.

Runs a fresh Go build or a caller-supplied binary with a temporary config.toml.
Supports --fake for testing without real containers, and --trace to view a
recorded task log in fake mode.

With --http :0 the kernel picks the port; the "listening" log line reports it.
"""

import argparse
import os
import shutil
import signal
import subprocess
import sys
import tempfile

ROOT_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def run(cmd):
    """Run cmd to its end and return its exit code; an exception, such as from a signal, stops it first."""
    proc = subprocess.Popen(cmd, cwd=ROOT_DIR)
    try:
        return proc.wait()
    except BaseException:
        proc.terminate()
        proc.wait()
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--http",
        default=":2242",
        help='HTTP listen address (default: ":2242", use ":0" for a free port)',
    )
    parser.add_argument(
        "--fake",
        action="store_true",
        help="Run with fake backend (no real containers)",
    )
    parser.add_argument(
        "--trace",
        help="view this recorded task log, parsed by its harness; implies --fake",
    )
    parser.add_argument("--binary", help="run this prebuilt caic executable instead of building one")
    args = parser.parse_args()
    if args.trace:
        args.fake = True
    binary = os.path.abspath(args.binary) if args.binary else None
    if binary and not os.access(binary, os.X_OK):
        parser.error(f"caic binary is not executable: {binary}")

    tmp_dir = tempfile.mkdtemp(prefix="caic-dev-")
    try:
        config_path = os.path.join(tmp_dir, "config.toml")
        with open(config_path, "w") as f:
            f.write(f'[server]\nhttp = "{args.http}"\n')

        # Exit through SystemExit, so that a signal stops the child and removes
        # tmp_dir. Ignore the next ones: "uv run" forwards a signal that the
        # process group also gets, and it must not cut the cleanup short.
        def handle_signal(signum, frame):
            signal.signal(signal.SIGINT, signal.SIG_IGN)
            signal.signal(signal.SIGTERM, signal.SIG_IGN)
            sys.exit(128 + signum)

        signal.signal(signal.SIGINT, handle_signal)
        signal.signal(signal.SIGTERM, handle_signal)

        if not binary:
            # Not "go run": it dies of a SIGTERM without stopping the server.
            binary = os.path.join(tmp_dir, "caic")
            # Without a version, the server does not update itself to a release.
            build = ["go", "build", "-buildvcs=false", "-o", binary]
            if args.fake:
                build.extend(["-tags", "e2e"])
            build.append("./backend/cmd/caic")
            code = run(build)
            if code:
                return code
        cmd = [binary, "-config-dir", tmp_dir]
        if args.trace:
            cmd.extend(["-trace", os.path.abspath(args.trace)])
        return run(cmd)
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
