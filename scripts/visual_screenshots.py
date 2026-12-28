#!/usr/bin/env python3
"""Render, then publish or check, deterministic frontend light and dark and glasses card documentation screenshots.

Publishing renders twice, requires both passes to match, and publishes the
first. --check renders once and fails when a tracked image no longer matches.
e2e/fonts.conf pins the frontend's fonts. The glasses cards are drawn in Go with
an embedded font, so they must match byte for byte."""

import argparse
import concurrent.futures
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass
from pathlib import Path

from screenshot_publish import publish_images, recover_images, validate_images

ROOT_DIR = Path(__file__).resolve().parent.parent
FRONTEND_VISUAL_PORTS = (41741, 41742)
FRONTEND_VISUAL_HOST = "127.0.0.1"
SCREENSHOT_DIR = ROOT_DIR / "e2e" / "screenshots" / "frontend"
IMAGE_SUFFIXES = frozenset({".avif", ".png", ".webp"})
# Each scene must publish a matched light and dark image. The widget animation is a single recording.
FRONTEND_SCENES = frozenset(
    {
        "desktop/navbar-messages-details",
        "desktop/overview",
        "desktop/overview-voice",
        "desktop/prompt-detail-long",
        "desktop/prompt-detail-short",
        "desktop/prompt-long",
        "desktop/prompt-short",
        "desktop/settings-general",
        "desktop/settings-mounts",
        "desktop/settings-server-error",
        "desktop/settings-server-error-details",
        "desktop/settings-server",
        "desktop/task-ask",
        "desktop/task-background",
        "desktop/task-detail",
        "desktop/task-history-reconnecting",
        "desktop/task-list-scrolled",
        "desktop/task-native-subagents",
        "desktop/task-repository-changes",
        "desktop/task-resources",
        "desktop/task-running",
        "desktop/task-stats",
        "desktop/task-turn",
        "desktop/task-turn-retry",
        "desktop/task-vnc",
        "desktop/task-widget",
        "desktop/usage",
        "mobile/navbar-messages-details",
        "mobile/overview",
        "mobile/overview-voice",
        "mobile/settings-general",
        "mobile/settings-mounts-mobile",
        "mobile/settings-server-error-mobile",
        "mobile/settings-server-mobile",
        "mobile/task-background",
        "mobile/task-detail-header-compact",
        "mobile/task-detail",
        "mobile/task-history-reconnecting",
        "mobile/task-list-scrolled-mobile",
        "mobile/task-repository-changes",
        "mobile/task-resources",
        "mobile/task-stats",
        "mobile/task-turn",
        "mobile/task-turn-retry",
        "mobile/usage",
        "mobile/voice-session",
    },
)
FRONTEND_SCENE_FILES = frozenset(
    f"{scene}-{scheme}.webp" for scene in FRONTEND_SCENES for scheme in ("light", "dark")
) | {"desktop/task-widget.avif"}
VISUAL_SEED = "caic-visual-v1"
# Playwright deletes test-results/ at the start of every run, so failed renders
# live beside it instead of inside it: they have to survive a re-run to be
# inspected.
FAILURE_DIR = ROOT_DIR / "visual-screenshots-failures"
FONTS_CONFIG = ROOT_DIR / "e2e" / "fonts.conf"
# The families that e2e/fonts.conf serves, with their packages.
FONT_PACKAGES = {
    "DejaVu Sans": "fonts-dejavu-core",
    "DejaVu Sans Mono": "fonts-dejavu-mono",
    "Liberation Sans": "fonts-liberation",
    "Noto Color Emoji": "fonts-noto-color-emoji",
}
GLASSES_DIR = ROOT_DIR / "e2e" / "screenshots" / "glasses"
# TestGlassesScreenshots in backend/internal/server/mcp_glasses_test.go draws these.
GLASSES_FILES = frozenset(
    f"{display}-{card}.png" for display in ("g2-faceclaw", "g2-stock", "halo") for card in ("list", "status")
)
MAX_LUMA_DELTA = 2
MAX_LUMA_ERROR_PER_MILLION_PIXELS = 20
FRONTEND_SPECS = (
    "e2e/tests/gen-screenshots.spec.ts",
    "e2e/tests/prompt-input.spec.ts",
)


@dataclass(frozen=True)
class LumaDifference:
    """Absolute decoded-luma differences between two image sequences."""

    maximum: int
    pixel_count: int
    total: int

    @property
    def allowed_total(self) -> int:
        return (self.pixel_count * MAX_LUMA_ERROR_PER_MILLION_PIXELS + 999_999) // 1_000_000

    @property
    def acceptable(self) -> bool:
        return self.maximum <= MAX_LUMA_DELTA and self.total <= self.allowed_total


def image_files(directory: Path) -> dict[str, Path]:
    """Return generated image files keyed by their relative POSIX path."""
    if not directory.is_dir():
        return {}
    return {
        path.relative_to(directory).as_posix(): path
        for path in sorted(directory.rglob("*"))
        if path.is_file() and path.suffix in IMAGE_SUFFIXES
    }


def video_layout(path: Path) -> str:
    """Return the ordered decoded-video layout reported by ffprobe."""
    result = subprocess.run(
        [
            "ffprobe",
            "-v",
            "error",
            "-select_streams",
            "v",
            "-show_entries",
            "stream=height,nb_frames,width",
            "-of",
            "csv=p=0",
            "-i",
            str(path),
        ],
        check=True,
        capture_output=True,
        text=True,
    )
    return result.stdout


def decoded_luma(path: Path) -> bytes:
    """Decode every frame to full-range BT.709 8-bit luminance."""
    result = subprocess.run(
        [
            "ffmpeg",
            "-v",
            "error",
            "-i",
            str(path),
            "-map",
            "0:v",
            "-vf",
            ("format=rgba,scale=in_color_matrix=bt709:out_color_matrix=bt709:in_range=full:out_range=full,format=gray"),
            "-pix_fmt",
            "gray",
            "-f",
            "rawvideo",
            "-",
        ],
        check=True,
        capture_output=True,
    )
    return result.stdout


def luma_difference(actual: bytes, expected: bytes) -> LumaDifference:
    """Measure absolute differences between equal-length decoded luma planes."""
    if len(actual) != len(expected):
        raise ValueError("decoded luma planes have different lengths")
    if actual == expected:
        return LumaDifference(maximum=0, pixel_count=len(actual), total=0)
    maximum = 0
    total = 0
    for actual_value, expected_value in zip(actual, expected, strict=True):
        delta = abs(actual_value - expected_value)
        maximum = max(maximum, delta)
        total += delta
    return LumaDifference(maximum=maximum, pixel_count=len(actual), total=total)


def image_difference(actual: Path, expected: Path) -> str | None:
    """Describe how two images differ beyond render noise, or return None when they match."""
    if actual.read_bytes() == expected.read_bytes():
        return None
    if video_layout(actual) != video_layout(expected):
        return "video layout differs"
    difference = luma_difference(decoded_luma(actual), decoded_luma(expected))
    if difference.acceptable:
        return None
    return (
        f"luminance differs (maximum {difference.maximum}/{MAX_LUMA_DELTA}, "
        f"total {difference.total}/{difference.allowed_total})"
    )


def compare_images(actual_dir: Path, expected_dir: Path, label: str) -> list[str]:
    """Return file-set, layout, and bounded decoded-luma differences."""
    actual = image_files(actual_dir)
    expected = image_files(expected_dir)
    differences: list[str] = []
    for name in sorted(actual.keys() - expected.keys()):
        differences.append(f"{label}: unexpected image {name}")
    for name in sorted(expected.keys() - actual.keys()):
        differences.append(f"{label}: missing image {name}")
    for name in sorted(actual.keys() & expected.keys()):
        difference = image_difference(actual[name], expected[name])
        if difference is not None:
            differences.append(f"{label}: {difference} for {name}")
    return differences


def keep_published_equivalents(rendered_dir: Path, published_dir: Path) -> None:
    """Replace each render that matches its published image within render noise by that image.

    Antialiased edges vary by a level or two between renders. The repeatability
    check tolerates that; without this step every update would still rewrite
    unchanged scenes.
    """
    rendered = image_files(rendered_dir)
    published = image_files(published_dir)
    for name in sorted(rendered.keys() & published.keys()):
        if image_difference(rendered[name], published[name]) is None:
            shutil.copyfile(published[name], rendered[name])


def require_available_loopback_ports(ports: tuple[int, ...]) -> None:
    """Fail clearly if a reserved frontend visual-test port is unavailable."""
    listeners: list[socket.socket] = []
    try:
        for port in ports:
            listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                listener.bind((FRONTEND_VISUAL_HOST, port))
            except OSError as exc:
                listener.close()
                raise RuntimeError(
                    f"Frontend screenshot port {port} is unavailable. Stop the process using it and retry.",
                ) from exc
            listeners.append(listener)
    finally:
        for listener in listeners:
            listener.close()


def ensure_browser() -> None:
    """Download the Chromium headless shell that Playwright pins, unless it is present."""
    subprocess.run(
        ["pnpm", "--silent", "exec", "tsx", "e2e/browser.ts", "--install"],
        cwd=ROOT_DIR,
        env={**os.environ, "CAIC_E2E_VISUALS": "1"},
        check=True,
    )


def run_frontend_spec(command: list[str], env: dict[str, str]) -> None:
    """Run a frontend visual spec quietly, replaying full output on failure."""
    result = subprocess.run(
        command,
        cwd=ROOT_DIR,
        env=env,
        capture_output=True,
        text=True,
    )
    if result.returncode == 0:
        return
    if result.stdout:
        print(result.stdout, file=sys.stderr, end="" if result.stdout.endswith("\n") else "\n")
    if result.stderr:
        print(result.stderr, file=sys.stderr, end="" if result.stderr.endswith("\n") else "\n")
    result.check_returncode()


def render_frontend(output_dir: Path, port: int, binary: Path) -> None:
    """Render the frontend visual tests into output_dir."""
    output_dir.mkdir(parents=True)
    env = os.environ.copy()
    env.update(
        {
            "CAIC_E2E_BINARY": str(binary),
            "CAIC_E2E_OUTPUT_DIR": str(FAILURE_DIR / "playwright" / output_dir.parent.name / output_dir.name),
            "CAIC_E2E_HOST": FRONTEND_VISUAL_HOST,
            "CAIC_E2E_PORT": str(port),
            "CAIC_E2E_SEED": VISUAL_SEED,
            "CAIC_E2E_VISUALS": "1",
            "CAIC_SCREENSHOT_DIR": str(output_dir),
            "CI": "",
            "FONTCONFIG_FILE": str(FONTS_CONFIG),
            "LC_ALL": "C.UTF-8",
            "TZ": "UTC",
        },
    )
    run_frontend_spec(
        ["pnpm", "exec", "playwright", "test", "--config", "e2e/playwright.config.ts", *FRONTEND_SPECS, "--workers=1"],
        env,
    )


def render_frontend_passes(first: Path, second: Path, binary: Path) -> None:
    """Render both isolated frontend passes concurrently."""
    require_available_loopback_ports(FRONTEND_VISUAL_PORTS)
    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as executor:
        futures = [
            executor.submit(render_frontend, output, port, binary)
            for output, port in zip((first, second), FRONTEND_VISUAL_PORTS, strict=True)
        ]
        for future in concurrent.futures.as_completed(futures):
            future.result()


def image_dimensions(path: Path) -> tuple[int, int]:
    """Return dimensions of the first image/video stream."""
    width, height, _ = video_layout(path).strip().splitlines()[0].split(",")
    return int(width), int(height)


def validate_frontend_images(directory: Path) -> None:
    """Validate the inventory and check each new pair shows a distinct, equally sized image."""
    dimensions: dict[str, tuple[int, int]] = {}

    def measure(path: Path) -> tuple[int, int]:
        size = image_dimensions(path)
        dimensions[path.relative_to(directory).as_posix()] = size
        return size

    validate_images(directory, FRONTEND_SCENE_FILES, IMAGE_SUFFIXES, measure)
    for scene in sorted(FRONTEND_SCENES):
        light = f"{scene}-light.webp"
        dark = f"{scene}-dark.webp"
        if dimensions[light] != dimensions[dark]:
            raise RuntimeError(f"Screenshot pair has different dimensions: {scene}")
        if (directory / light).read_bytes() == (directory / dark).read_bytes():
            raise RuntimeError(f"Screenshot pair has identical images: {scene}")


def validate_previous_images(directory: Path) -> None:
    """Allow recovery of an earlier catalog with different scene names."""
    validate_images(directory, None, IMAGE_SUFFIXES, image_dimensions)


def publish_screenshots(source_dir: Path) -> None:
    """Publish validated frontend images while retaining recoverable prior images."""
    publish_images(
        source_dir,
        ROOT_DIR,
        SCREENSHOT_DIR,
        validate_frontend_images,
        validate_previous_images,
    )


def render_glasses(output_dir: Path) -> None:
    """Draw the glasses cards through the production card path into output_dir."""
    output_dir.mkdir(parents=True)
    subprocess.run(
        ["go", "test", "-count=1", "-run", "^TestGlassesScreenshots$", "./backend/internal/server/"],
        cwd=ROOT_DIR,
        env={**os.environ, "CAIC_GLASSES_SCREENSHOTS": str(output_dir)},
        check=True,
        stdout=subprocess.DEVNULL,
    )


def validate_glasses_images(directory: Path) -> None:
    """Validate the exact glasses card inventory."""
    validate_images(directory, GLASSES_FILES, frozenset({".png"}), image_dimensions)


def validate_previous_glasses_images(directory: Path) -> None:
    """Allow recovery of an earlier glasses catalog with different card names."""
    validate_images(directory, None, frozenset({".png"}), image_dimensions)


def update_glasses(tmp_dir: Path) -> bool:
    """Render the glasses cards twice and publish them when both passes are byte-identical."""
    recover_images(ROOT_DIR, GLASSES_DIR, validate_previous_glasses_images)
    first = tmp_dir / "glasses" / "first"
    second = tmp_dir / "glasses" / "second"
    print("Rendering glasses screenshots (passes 1/2 and 2/2)...")
    render_glasses(first)
    render_glasses(second)
    names = sorted(path.name for path in first.iterdir())
    differences = [name for name in names if (first / name).read_bytes() != (second / name).read_bytes()]
    if differences:
        print(f"glasses repeatability: {', '.join(differences)} differ", file=sys.stderr)
        artifacts = preserve_failure("glasses", first, second)
        print(f"Failed render artifacts: {artifacts}", file=sys.stderr)
        return False
    publish_images(first, ROOT_DIR, GLASSES_DIR, validate_glasses_images, validate_previous_glasses_images)
    print("Updated glasses screenshots.")
    return True


def missing_font_packages() -> list[str]:
    """Return the packages of the pinned fonts that this host lacks."""
    result = subprocess.run(
        ["fc-list", ":", "family"],
        env={**os.environ, "FONTCONFIG_FILE": str(FONTS_CONFIG)},
        check=True,
        capture_output=True,
        text=True,
    )
    families = {family for line in result.stdout.splitlines() for family in line.split(",")}
    return sorted({package for family, package in FONT_PACKAGES.items() if family not in families})


def check_screenshots(tmp_dir: Path, binary: Path) -> bool:
    """Render every image once and report the tracked ones that no longer match."""
    glasses = tmp_dir / "glasses"
    frontend = tmp_dir / "frontend"
    print("Rendering screenshots to compare with the tracked ones...")
    render_glasses(glasses)
    require_available_loopback_ports(FRONTEND_VISUAL_PORTS[:1])
    render_frontend(frontend, FRONTEND_VISUAL_PORTS[0], binary)
    differences = [
        *compare_images(glasses, GLASSES_DIR, "glasses"),
        *compare_images(frontend, SCREENSHOT_DIR, "frontend"),
    ]
    if not differences:
        print("The tracked screenshots are current.")
        return True
    print("\n".join(differences), file=sys.stderr)
    for platform, rendered, tracked in (("glasses", glasses, GLASSES_DIR), ("frontend", frontend, SCREENSHOT_DIR)):
        preserve_failure(platform, rendered, tracked)
    print(
        f"Run make screenshots-update and commit e2e/screenshots. {FAILURE_DIR} holds the new renders in first/ and "
        "the tracked images in second/.",
        file=sys.stderr,
    )
    return False


def preserve_failure(platform: str, first: Path, second: Path) -> Path:
    """Preserve both compared image sets in the ignored failure directory."""
    destination = FAILURE_DIR / platform
    if destination.exists():
        shutil.rmtree(destination)
    shutil.copytree(first, destination / "first")
    shutil.copytree(second, destination / "second")
    return destination


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="compare one render with the tracked images")
    args = parser.parse_args()
    started = time.monotonic()
    # The renderers encode webp and the repeatability comparison decodes it.
    for executable in ("fc-list", "ffmpeg", "ffprobe"):
        if shutil.which(executable) is None:
            print(f"{executable} is required for documentation screenshots", file=sys.stderr)
            return 1
    if missing := missing_font_packages():
        print(f"Documentation screenshots need these packages: {' '.join(missing)}", file=sys.stderr)
        return 1
    ensure_browser()
    if not args.check:
        recover_images(ROOT_DIR, SCREENSHOT_DIR, validate_previous_images)

    with tempfile.TemporaryDirectory(prefix="caic-visual-") as tmp:
        tmp_dir = Path(tmp)
        if not args.check and not update_glasses(tmp_dir):
            return 1
        binary = tmp_dir / "caic-fake"
        subprocess.run(
            ["go", "build", "-tags", "e2e", "-o", str(binary), "./backend/cmd/caic"], cwd=ROOT_DIR, check=True
        )
        if args.check:
            current = check_screenshots(tmp_dir, binary)
            print(f"Screenshots check: {time.monotonic() - started:.2f}s")
            return 0 if current else 1
        first = tmp_dir / "frontend" / "first"
        second = tmp_dir / "frontend" / "second"
        print("Rendering frontend screenshots (passes 1/2 and 2/2)...")
        render_frontend_passes(first, second, binary)

        differences = compare_images(first, second, "frontend repeatability")
        if differences:
            print("\n".join(differences), file=sys.stderr)
            artifacts = preserve_failure("frontend", first, second)
            print(f"Failed render artifacts: {artifacts}", file=sys.stderr)
            return 1

        keep_published_equivalents(first, SCREENSHOT_DIR)
        publish_screenshots(first)
        print("Updated frontend screenshots.")
    print(f"Screenshots update: {time.monotonic() - started:.2f}s")
    return 0


if __name__ == "__main__":
    sys.exit(main())
