// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// The work of fetch-kui-styles.js, as a module that tests can run with a stubbed fetch.

import { createHash } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";

// base-external.css is Kaizen's base for open-source projects: base.css carries NVIDIA Sans
// and proprietary icons that only NVIDIA-licensed projects may ship.
const files = ["base-external.css", "components.css"];

// Downloads the stylesheets of Kaizen UI Foundations `version`, checks each against its
// sha256 in the lock file at URL `lockFile` (or, with `updateLock`, records it there), and
// writes kui.css and kui-notices.md into the directory URL `outDir`. A failed download or
// check throws before anything is written.
//
// The pins mean a file changed on the CDN cannot reach the bundle unnoticed. `updateLock`
// pins a version that has no pins yet, as after a Kaizen upgrade. It refuses a version that
// has pins unless `force` is set too, because a mismatch on the same version means the CDN
// changed the file, and that change should be checked before it is pinned.
export async function fetchKuiStyles({ version, lockFile, outDir, updateLock = false, force = false }) {
  const lock = JSON.parse(await readFile(lockFile, "utf8"));
  const pins = lock[version];
  if (!pins && !updateLock) {
    throw new Error(
      `kui-styles.lock.json has no pins for Kaizen UI Foundations ${version}: add them with "npm run update-styles-lock" in ui/`,
    );
  }
  if (pins && updateLock && !force) {
    throw new Error(
      `kui-styles.lock.json already pins Kaizen UI Foundations ${version}: if the CDN changed a file, check the change, then re-pin with "npm run update-styles-lock -- --force" in ui/`,
    );
  }

  const cdn = `https://webassets.nvidia.com/kaizen-ui-foundations/${version}`;
  const downloads = await Promise.all(
    files.map(async (file) => {
      const url = `${cdn}/${file}`;
      // fetch's own error on a network failure, "fetch failed", does not name the URL.
      const response = await fetch(url).catch((error) => {
        throw new Error(`fetching ${url}: ${error.message}`, { cause: error });
      });
      if (!response.ok) {
        throw new Error(`fetching ${url}: ${response.status} ${response.statusText}`);
      }
      // The pin covers the file as served, before anything below changes it.
      const bytes = new Uint8Array(await response.arrayBuffer());
      return { file, bytes, sha256: createHash("sha256").update(bytes).digest("hex") };
    }),
  );

  if (updateLock) {
    lock[version] = Object.fromEntries(downloads.map(({ file, sha256 }) => [file, sha256]));
    await writeFile(lockFile, `${JSON.stringify(lock, null, 2)}\n`);
  } else {
    for (const { file, sha256 } of downloads) {
      if (sha256 !== pins[file]) {
        throw new Error(`${cdn}/${file} has sha256 ${sha256}, but kui-styles.lock.json pins ${pins[file] ?? "none"}`);
      }
    }
  }

  const parts = downloads.map(({ file, bytes }) => {
    const text = new TextDecoder().decode(bytes);
    // The @font-face rules that load fonts from the CDN are dropped, so text falls back to
    // local fonts.
    const css = text.replace(/@font-face\s*\{[^}]*url\(\s*["']?https?:[^}]*\}/g, "");
    return { file, css: `/* --- ${file}, Kaizen UI Foundations ${version} --- */\n${css}`, notice: leadingNotice(text) };
  });
  await mkdir(outDir, { recursive: true });
  await writeFile(new URL("kui.css", outDir), parts.map((part) => part.css).join("\n\n"));
  // A stylesheet's leading comment is its license notice: base-external.css's says the NVIDIA
  // GUI Icons embedded in it are CC-BY-4.0. The minifier drops comments, so the notices are
  // also written to kui-notices.md, which vite.config.ts appends to the build's
  // THIRD_PARTY_LICENSES.md.
  await writeFile(
    new URL("kui-notices.md", outDir),
    parts
      .filter((part) => part.notice)
      .map((part) => `### ${part.file}\n\n${part.notice}\n`)
      .join("\n"),
  );
}

// The text of the comment the stylesheet starts with, without its comment markers, or "".
function leadingNotice(css) {
  const match = /^\s*\/\*([\s\S]*?)\*\//.exec(css);
  if (!match) {
    return "";
  }
  return match[1]
    .split("\n")
    .map((line) => line.replace(/^\s*\*+ ?/, "").trimEnd())
    .join("\n")
    .trim();
}
