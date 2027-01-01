// Tests for the page opened after sign-in.

import { it } from "node:test";

import { expect } from "@tests/expect";

import { nextPage } from "./nextPage";

it("accepts a page of this server", () => {
  expect(nextPage("/settings?tab=a#b")?.href).toBe(`${window.location.origin}/settings?tab=a#b`);
});

it("refuses an address that leaves this server", () => {
  for (const next of [
    undefined,
    "",
    "settings",
    "https://example.com/",
    "//",
    "//example.com/",
    "/\\example.com/",
    "/\t/example.com/",
    "javascript:alert(1)",
    ["/a", "/b"],
  ])
    expect(nextPage(next)).toBe(null);
});
