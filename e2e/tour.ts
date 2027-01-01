// Composes the product tour: a timeline of interface stills with a camera, a cursor, and captions, rendered frame by frame.
import type { Browser } from "@playwright/test";
import { copyFileSync, mkdirSync } from "node:fs";
import path from "node:path";

interface Box {
  x: number;
  y: number;
  width: number;
  height: number;
}

export const tourThemes = ["light", "dark"] as const;
export type TourTheme = (typeof tourThemes)[number];

/** One stretch of the timeline. Coordinates are CSS pixels in the captured window. */
export interface Beat {
  /** PNG of the interface in each theme at tourWindow, at stillScale times its size. */
  still: Record<TourTheme, Buffer>;
  seconds: number;
  caption: string;
  /** The region that the camera frames; the whole window without one. */
  focus?: Box;
  /** The element that the cursor reaches before the beat ends. */
  cursor?: Box;
  /** Presses the cursor at the end of the beat. */
  click?: boolean;
  /** Replaces the previous still at once instead of fading. */
  cut?: boolean;
}

/** Portrait shows the phone interface near its real size on a phone, so its camera never moves. */
const portrait = process.env.CAIC_TOUR_LAYOUT === "portrait";
/** The captured browser window. The caption sits above it, because a player's button covers the bottom of the video. */
export const tourWindow = portrait ? { width: 360, height: 640 } : { width: 1200, height: 700 };
const border = portrait
  ? { margin: 12, top: 48, caption: 17, radius: 10 }
  : { margin: 40, top: 76, caption: 30, radius: 12 };
const canvas = {
  width: tourWindow.width + 2 * border.margin,
  height: tourWindow.height + border.top + (portrait ? 12 : 24),
};
const palettes = {
  light: { canvas: "#dbe5f0", window: "#f4f7fb", text: "#1b2735", press: "#1864a9", shadow: "rgb(16 24 40 / 0.22)" },
  dark: { canvas: "#222d39", window: "#131920", text: "#eef5fc", press: "#7ebcff", shadow: "rgb(0 0 0 / 0.55)" },
};
const draft = process.env.CAIC_TOUR_DRAFT === "1";
const frameScale = draft ? 1 : 2;
const maxZoom = portrait ? 1 : 2;
/** Keeps the closest camera sharp in the final video; a draft trades that for speed. */
export const stillScale = draft ? 1 : frameScale * maxZoom;
const framesPerSecond = Number(process.env.CAIC_TOUR_FRAME_RATE);
const focusMargin = 12;
const cameraSeconds = 0.8;
const fadeSeconds = 0.15;
const cursorSeconds = 0.8;
const pressSeconds = 0.3;

const ease = (value: number) => {
  const t = Math.min(1, Math.max(0, value));
  return t * t * (3 - 2 * t);
};
const mix = (from: number, to: number, t: number) => from + (to - from) * t;

interface Camera {
  zoom: number;
  x: number;
  y: number;
}

/** Fits the width of a region from its top, without showing past the window. */
function cameraFor(focus: Box | undefined): Camera {
  if (!focus || portrait) return { zoom: 1, x: 0, y: 0 };
  const zoom = Math.min(maxZoom, tourWindow.width / (focus.width + 2 * focusMargin));
  const place = (start: number, window: number) => Math.min(window - window / zoom, Math.max(0, start - focusMargin));
  return { zoom, x: place(focus.x, tourWindow.width), y: place(focus.y, tourWindow.height) };
}

const stage = (theme: TourTheme) => `<!doctype html>
<meta charset="utf-8" />
<style>
  body { margin: 0; width: ${canvas.width}px; height: ${canvas.height}px; overflow: hidden; background: ${palettes[theme].canvas}; }
  #window {
    position: absolute; left: ${border.margin}px; top: ${border.top}px; width: ${tourWindow.width}px; height: ${tourWindow.height}px;
    overflow: hidden; border-radius: ${border.radius}px; background: ${palettes[theme].window}; box-shadow: 0 8px 32px ${palettes[theme].shadow};
  }
  #scene { position: absolute; inset: 0; transform-origin: 0 0; }
  #scene img { position: absolute; width: ${tourWindow.width}px; height: ${tourWindow.height}px; }
  /* A phone has no cursor, only the mark of a tap. */
  #cursor { position: absolute; width: 26px; margin: -2px 0 0 -4px; display: ${portrait ? "none" : "block"}; }
  #press { position: absolute; width: 44px; height: 44px; margin: -22px; border-radius: 50%; background: ${palettes[theme].press}; }
  #caption {
    position: absolute; left: 0; right: 0; top: 0; text-align: center;
    color: ${palettes[theme].text}; font: 700 ${border.caption}px/${border.top}px "DejaVu Sans";
  }
</style>
<div id="window">
  <div id="scene"></div>
  <div id="press"></div>
  <svg id="cursor" viewBox="0 0 24 32"><path d="M2 2v23l6-5 4 9 4-2-4-9h8z" fill="#1b2735" stroke="#fff" stroke-width="2" /></svg>
</div>
<div id="caption"></div>`;

/** Writes the timeline in one theme to numbered PNG frames in directory. */
export async function renderTour(browser: Browser, beats: Beat[], theme: TourTheme, directory: string): Promise<void> {
  mkdirSync(directory);
  const context = await browser.newContext({ viewport: canvas, deviceScaleFactor: frameScale });
  const page = await context.newPage();
  await page.setContent(stage(theme));
  await page.evaluate(
    async (stills) => {
      const images = stills.map((data) => {
        const image = new Image();
        image.src = `data:image/png;base64,${data}`;
        return image;
      });
      await Promise.all([document.fonts.ready, ...images.map((image) => image.decode())]);
      Object.assign(window, { tourImages: images });
    },
    beats.map((beat) => beat.still[theme].toString("base64")),
  );

  let camera = cameraFor(beats[0]?.focus);
  let pointer = { x: tourWindow.width * 0.7, y: tourWindow.height * 0.8 };
  let frame = 0;
  let elapsed = 0;
  let previous = "";
  for (const [index, beat] of beats.entries()) {
    const from = camera;
    const start = pointer;
    const target = cameraFor(beat.focus);
    const goal = beat.cursor && {
      x: beat.cursor.x + Math.min(beat.cursor.width / 2, 340),
      y: beat.cursor.y + beat.cursor.height / 2,
    };
    elapsed += beat.seconds;
    // Round the running total, so short beats do not drift.
    const end = Math.round(elapsed * framesPerSecond);
    const count = end - frame;
    for (let step = 0; step < count; step++, frame++) {
      const seconds = step / framesPerSecond;
      const left = (count - step) / framesPerSecond;
      // The camera waits for the fade: two layouts that move while they blend leave ghosts.
      const move = ease((seconds - fadeSeconds) / cameraSeconds);
      camera = {
        zoom: mix(from.zoom, target.zoom, move),
        x: mix(from.x, target.x, move),
        y: mix(from.y, target.y, move),
      };
      if (goal) {
        const travel = ease(1 - (left - pressSeconds) / cursorSeconds);
        pointer = { x: mix(start.x, goal.x, travel), y: mix(start.y, goal.y, travel) };
      }
      const state = {
        before: Math.max(0, index - 1),
        after: index,
        fade: beat.cut || index === 0 ? 1 : ease(seconds / fadeSeconds),
        camera,
        pointer: { x: (pointer.x - camera.x) * camera.zoom, y: (pointer.y - camera.y) * camera.zoom },
        press: beat.click && left < pressSeconds ? 1 - left / pressSeconds : 0,
        caption: beat.caption,
      };
      const file = path.join(directory, `frame-${String(frame).padStart(5, "0")}.png`);
      const key = JSON.stringify(state);
      if (key === previous) {
        copyFileSync(path.join(directory, `frame-${String(frame - 1).padStart(5, "0")}.png`), file);
        continue;
      }
      previous = key;
      await page.evaluate((value) => {
        const images = (window as unknown as { tourImages: HTMLImageElement[] }).tourImages;
        const scene = document.getElementById("scene")!;
        const before = images[value.before]!;
        const after = images[value.after]!;
        before.style.opacity = "1";
        after.style.opacity = String(value.fade);
        scene.replaceChildren(...(value.fade < 1 ? [before, after] : [after]));
        scene.style.transform = `scale(${value.camera.zoom}) translate(${-value.camera.x}px, ${-value.camera.y}px)`;
        const cursor = document.getElementById("cursor")!;
        const press = document.getElementById("press")!;
        for (const element of [cursor, press]) {
          element.style.left = `${value.pointer.x}px`;
          element.style.top = `${value.pointer.y}px`;
        }
        press.style.opacity = String(value.press && 0.45 * (1 - value.press));
        press.style.transform = `scale(${0.4 + value.press})`;
        document.getElementById("caption")!.textContent = value.caption;
      }, state);
      await page.screenshot({ path: file });
    }
  }
  await context.close();
}
