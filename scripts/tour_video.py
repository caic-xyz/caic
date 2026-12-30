#!/usr/bin/env python3
"""Render the product tour from the interface into a directory, as HLS and AV1 video with a poster, or as a draft.

e2e/tests/gen-tour.spec.ts holds the story and e2e/tour.ts the camera, cursor, and captions."""

import argparse
import concurrent.futures
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

from visual_screenshots import ROOT_DIR, ensure_browser, missing_font_packages, render_frontend

TOUR_SPEC = "e2e/tests/gen-tour.spec.ts"
# Label the color space, which a player would otherwise have to guess.
COLOR_FILTER = (
    "scale=out_color_matrix=bt709:out_range=tv,format=yuv420p,"
    "setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv"
)
# Cloudflare's static assets serve no byte ranges. Without them, Safari does not play an MP4 file and Chrome cannot
# seek in one, but both fetch whole HLS segments. Safari gets H.264 because it plays AV1 only on hardware that decodes
# it. main() repackages the AV1 video as an MP4 file for browsers without HLS, such as Firefox.
ENCODERS = {
    "tour-h264.m3u8": ("-c:v", "libx264", "-crf", "28", "-preset", "slow", "-tune", "animation"),
    "tour-av1.m3u8": ("-c:v", "libsvtav1", "-crf", "45", "-preset", "4", "-g", "180"),
}
DRAFT_ENCODERS = {"tour-draft.mp4": ("-c:v", "libx264", "-crf", "23", "-preset", "ultrafast")}


def encode(frames: Path, output: Path, frame_rate: int, encoder: tuple[str, ...]) -> None:
    """Encode the numbered frames as a silent video, in the container that the output's extension names."""
    container = ("-movflags", "+faststart")
    if output.suffix == ".m3u8":
        container = (
            *("-hls_playlist_type", "vod", "-hls_time", "6", "-hls_segment_type", "fmp4"),
            *("-hls_fmp4_init_filename", f"{output.stem}-init.mp4"),
            *("-hls_segment_filename", str(output.with_name(f"{output.stem}-%d.m4s"))),
        )
    subprocess.run(
        [
            *("ffmpeg", "-v", "error", "-framerate", str(frame_rate), "-i", str(frames / "frame-%05d.png")),
            *("-vf", COLOR_FILTER, *encoder, *container, str(output)),
        ],
        check=True,
    )


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("directory", type=Path, help="existing directory that receives the files")
    parser.add_argument("--draft", action="store_true", help="render only a small preview, tour-draft.mp4")
    args = parser.parse_args()
    if not args.directory.is_dir():
        parser.error(f"not a directory: {args.directory}")
    started = time.monotonic()
    if shutil.which("ffmpeg") is None:
        print("ffmpeg is required for the tour video", file=sys.stderr)
        return 1
    if missing := missing_font_packages():
        print(f"The tour video needs these packages: {' '.join(missing)}", file=sys.stderr)
        return 1
    encoders, frame_rate = (DRAFT_ENCODERS, 15) if args.draft else (ENCODERS, 30)
    # e2e/tour.ts reads these; a draft has fewer and smaller frames.
    os.environ["CAIC_TOUR_FRAME_RATE"] = str(frame_rate)
    os.environ["CAIC_TOUR_DRAFT"] = "1" if args.draft else "0"
    subprocess.run(["make", "--silent", "frontend-build"], cwd=ROOT_DIR, check=True)
    ensure_browser()
    with tempfile.TemporaryDirectory(prefix="caic-tour-") as tmp:
        tmp_dir = Path(tmp)
        binary = tmp_dir / "caic-fake"
        subprocess.run(
            ["go", "build", "-tags", "e2e", "-o", str(binary), "./backend/cmd/caic"], cwd=ROOT_DIR, check=True
        )
        frames = tmp_dir / "frames"
        render_frontend(frames, binary, (TOUR_SPEC,))
        output = tmp_dir / "videos"
        output.mkdir()
        with concurrent.futures.ThreadPoolExecutor() as executor:
            for encoded in [
                executor.submit(encode, frames, output / name, frame_rate, encoder)
                for name, encoder in encoders.items()
            ]:
                encoded.result()
        if not args.draft:
            subprocess.run(
                ["ffmpeg", "-v", "error", "-i", str(output / "tour-av1.m3u8"), "-c", "copy", "-movflags", "+faststart"]
                + [str(output / "tour-av1.mp4")],
                check=True,
            )
            subprocess.run(
                ["ffmpeg", "-v", "error", "-i", str(frames / "frame-00000.png"), "-lossless", "1"]
                + [str(output / "tour-poster.webp")],
                check=True,
            )
            # A shorter tour has fewer HLS segments; the website would keep serving the extra ones.
            for segment in args.directory.glob("tour-*.m4s"):
                segment.unlink()
        for path in sorted(output.iterdir()):
            shutil.copyfile(path, args.directory / path.name)
            print(f"{args.directory / path.name}: {path.stat().st_size // 1024} KiB")
    print(f"Tour render: {time.monotonic() - started:.2f}s")
    return 0


if __name__ == "__main__":
    sys.exit(main())
