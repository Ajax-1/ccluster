// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

import { createHash } from "node:crypto";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fetchKuiStyles } from "./kui-styles.js";

const version = "1.21.0";
const cdn = `https://webassets.nvidia.com/kaizen-ui-foundations/${version}`;
const served = {
  "base-external.css":
    "/* Icons: CC-BY-4.0 */\n@font-face{font-family:Icons;src:url(https://cdn.example/icons.woff2)}\n.icon{color:red}\n",
  "components.css": ".button{color:blue}\n",
};

function sha256(text) {
  return createHash("sha256").update(text).digest("hex");
}

const pins = {
  "base-external.css": sha256(served["base-external.css"]),
  "components.css": sha256(served["components.css"]),
};

let dir = "";

beforeEach(async () => {
  dir = await mkdtemp(join(tmpdir(), "kui-styles-"));
  vi.spyOn(globalThis, "fetch").mockImplementation((url) => {
    const body = served[String(url).replace(`${cdn}/`, "")];
    return Promise.resolve(body === undefined ? new Response("", { status: 404 }) : new Response(body));
  });
});

afterEach(async () => {
  await rm(dir, { recursive: true, force: true });
});

// Runs fetchKuiStyles with `lock` as the lock file and `options` such as updateLock, writing
// into dir/generated.
async function fetchWithLock(lock, options = {}) {
  const lockFile = pathToFileURL(join(dir, "kui-styles.lock.json"));
  await writeFile(lockFile, JSON.stringify(lock));
  await fetchKuiStyles({ version, lockFile, outDir: pathToFileURL(join(dir, "generated/")), ...options });
}

describe("fetchKuiStyles", () => {
  it("writes the stylesheets when each matches its pin, which covers the file as served", async () => {
    await fetchWithLock({ [version]: pins });

    const css = await readFile(join(dir, "generated", "kui.css"), "utf8");
    expect(css).toContain(".icon{color:red}");
    expect(css).toContain(".button{color:blue}");
    expect(css).not.toContain("@font-face");
    expect(await readFile(join(dir, "generated", "kui-notices.md"), "utf8")).toContain("Icons: CC-BY-4.0");
  });

  it("fails on a mismatch, naming the file and both hashes, and writes nothing", async () => {
    const stale = sha256("an older components.css");

    await expect(fetchWithLock({ [version]: { ...pins, "components.css": stale } })).rejects.toThrow(
      `${cdn}/components.css has sha256 ${pins["components.css"]}, but kui-styles.lock.json pins ${stale}`,
    );
    expect(await readdir(dir)).toEqual(["kui-styles.lock.json"]);
  });

  it("fails for a version with no pins, naming the command that adds them, and writes nothing", async () => {
    await expect(fetchWithLock({ "1.20.0": pins })).rejects.toThrow(
      `kui-styles.lock.json has no pins for Kaizen UI Foundations ${version}: add them with "npm run update-styles-lock" in ui/`,
    );
    expect(await readdir(dir)).toEqual(["kui-styles.lock.json"]);
  });

  it("fails on a network error, naming the URL, and writes nothing", async () => {
    vi.mocked(fetch).mockRejectedValue(new TypeError("fetch failed"));

    await expect(fetchWithLock({ [version]: pins })).rejects.toThrow(`fetching ${cdn}/base-external.css: fetch failed`);
    expect(await readdir(dir)).toEqual(["kui-styles.lock.json"]);
  });

  it("pins the files as served with updateLock, keeping other versions' pins", async () => {
    const older = { "base-external.css": sha256("a"), "components.css": sha256("b") };

    await fetchWithLock({ "1.20.0": older }, { updateLock: true });

    expect(JSON.parse(await readFile(join(dir, "kui-styles.lock.json"), "utf8"))).toEqual({
      "1.20.0": older,
      [version]: pins,
    });
    expect(await readFile(join(dir, "generated", "kui.css"), "utf8")).toContain(".button{color:blue}");
  });

  it("refuses with updateLock to replace the version's pins unless forced, and writes nothing", async () => {
    const lock = { [version]: { ...pins, "components.css": sha256("c") } };

    await expect(fetchWithLock(lock, { updateLock: true })).rejects.toThrow(
      `kui-styles.lock.json already pins Kaizen UI Foundations ${version}: if the CDN changed a file, check the change, then re-pin with "npm run update-styles-lock -- --force" in ui/`,
    );
    expect(await readdir(dir)).toEqual(["kui-styles.lock.json"]);
    expect(JSON.parse(await readFile(join(dir, "kui-styles.lock.json"), "utf8"))).toEqual(lock);
  });

  it("replaces the version's pins with updateLock and force", async () => {
    await fetchWithLock({ [version]: { ...pins, "components.css": sha256("c") } }, { updateLock: true, force: true });

    expect(JSON.parse(await readFile(join(dir, "kui-styles.lock.json"), "utf8"))).toEqual({ [version]: pins });
  });
});
