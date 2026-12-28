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
    parser.add_argument("--binary", help="run this prebuilt caic executable instead of go run")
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

        if binary:
            cmd = [binary, "-config-dir", tmp_dir]
        else:
            cmd = ["go", "run"]
            if args.fake:
                cmd.extend(["-tags", "e2e"])
            cmd.extend(["./backend/cmd/caic", "-config-dir", tmp_dir])
        if args.trace:
            cmd.extend(["-trace", os.path.abspath(args.trace)])

        proc = subprocess.Popen(cmd, cwd=ROOT_DIR)

        def handle_signal(signum, frame):
            proc.terminate()

        signal.signal(signal.SIGINT, handle_signal)
        signal.signal(signal.SIGTERM, handle_signal)

        proc.wait()
        return proc.returncode
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
