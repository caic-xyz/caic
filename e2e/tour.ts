// Composes the product tour: a timeline of interface stills with a camera, a cursor, captions, and a phone frame, rendered frame by frame.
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

/** Portrait shows the app on a phone, near its real size for a visitor on a phone, so its camera never moves. */
export const portrait = process.env.CAIC_TOUR_LAYOUT === "portrait";
/** The captured browser window. The caption sits above it, because a player's button covers the bottom of the video. */
export const tourWindow = portrait ? { width: 360, height: 640 } : { width: 1200, height: 700 };
/** The phone around a portrait window: its bezel, and the system's status and gesture bars, which hold its round corners. */
const phone = { bezel: 7, status: 30, gesture: 18, radius: 25 };
const border = portrait ? { margin: 8 + phone.bezel, top: 46, caption: 17 } : { margin: 40, top: 76, caption: 30 };
const windowTop = border.top + (portrait ? phone.bezel + phone.status : 0);
const canvas = {
  width: tourWindow.width + 2 * border.margin,
  height: windowTop + tourWindow.height + (portrait ? phone.gesture + phone.bezel + 10 : 24),
};
/** bottomBar is the color of the app's voice bar, which the gesture bar continues. */
const palettes = {
  light: {
    canvas: "#dbe5f0",
    bezel: "#1b2735",
    bottomBar: "#dce6f1",
    window: "#f4f7fb",
    text: "#1b2735",
    press: "#1864a9",
    shadow: "rgb(16 24 40 / 0.22)",
  },
  dark: {
    canvas: "#222d39",
    bezel: "#4a5a6b",
    bottomBar: "#202b36",
    window: "#131920",
    text: "#eef5fc",
    press: "#7ebcff",
    shadow: "rgb(0 0 0 / 0.55)",
  },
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

// Material Symbols: signal_cellular_alt, wifi, and battery_full.
const statusIcons = [
  "M200-160v-240h120v240H200Zm240 0v-440h120v440H440Zm240 0v-640h120v640H680Z",
  "M480-120q-42 0-71-29t-29-71q0-42 29-71t71-29q42 0 71 29t29 71q0 42-29 71t-71 29ZM254-346l-84-86q59-59 138.5-93.5T480-560q92 0 171.5 35T790-430l-84 84q-44-44-102-69t-124-25q-66 0-124 25t-102 69ZM84-516 0-600q92-94 215-147t265-53q142 0 265 53t215 147l-84 84q-77-77-178.5-120.5T480-680q-116 0-217.5 43.5T84-516Z",
  "M320-80q-17 0-28.5-11.5T280-120v-640q0-17 11.5-28.5T320-800h80v-80h160v80h80q17 0 28.5 11.5T680-760v640q0 17-11.5 28.5T640-80H320Z",
].map((icon) => `<svg viewBox="0 -960 960 960"><path d="${icon}" /></svg>`);

const phoneStage = `<div id="phone">
  <div id="status"><span>12:00</span><i></i><span>${statusIcons.join("")}</span></div>
  <div id="gesture"><i></i></div>
</div>`;

const stage = (theme: TourTheme) => `<!doctype html>
<meta charset="utf-8" />
<style>
  body { margin: 0; width: ${canvas.width}px; height: ${canvas.height}px; overflow: hidden; background: ${palettes[theme].canvas}; }
  #window {
    position: absolute; left: ${border.margin}px; top: ${windowTop}px; width: ${tourWindow.width}px; height: ${tourWindow.height}px;
    overflow: hidden; background: ${palettes[theme].window};
    ${portrait ? "" : `border-radius: 12px; box-shadow: 0 8px 32px ${palettes[theme].shadow};`}
  }
  #phone {
    position: absolute; box-sizing: border-box; left: ${border.margin - phone.bezel}px; top: ${border.top}px;
    width: ${tourWindow.width + 2 * phone.bezel}px; height: ${tourWindow.height + phone.status + phone.gesture + 2 * phone.bezel}px;
    display: flex; flex-direction: column; justify-content: space-between; overflow: hidden;
    border: ${phone.bezel}px solid ${palettes[theme].bezel}; border-radius: ${phone.radius}px;
    background: ${palettes[theme].window};
    /* It fades out before the canvas ends, which would otherwise cut it into a visible edge. */
    box-shadow: 0 2px 7px ${palettes[theme].shadow};
    color: ${palettes[theme].text}; font: 600 12px "DejaVu Sans";
  }
  #status { height: ${phone.status}px; padding: 0 16px; display: flex; align-items: center; justify-content: space-between; }
  #status span { width: 60px; display: flex; gap: 2px; }
  #status span:last-child { justify-content: end; }
  #status i { width: 11px; height: 11px; border-radius: 50%; background: #000; }
  #status svg { width: 15px; height: 15px; fill: currentcolor; }
  #gesture { height: ${phone.gesture}px; display: grid; place-items: center; background: ${palettes[theme].bottomBar}; }
  #gesture i { width: 108px; height: 4px; border-radius: 2px; background: currentcolor; }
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
${portrait ? phoneStage : ""}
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
