// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Fetches the Kaizen UI stylesheets for the installed @nvidia/foundations-react-core
// version into src/generated/kui.css, which src/styles.css imports. Kaizen publishes its
// CSS only to NVIDIA's CDN; bundling it keeps ccluster server self-contained, as its
// Content-Security-Policy allows nothing from another origin. kui-styles.js does the work,
// so that tests can import it.

import { readFile } from "node:fs/promises";
import { argv } from "node:process";
import { fetchKuiStyles } from "./kui-styles.js";

const { version } = JSON.parse(
  await readFile(new URL("../node_modules/@nvidia/foundations-react-core/package.json", import.meta.url), "utf8"),
);
const updateLock = argv.includes("--update-lock");
await fetchKuiStyles({
  version,
  lockFile: new URL("../kui-styles.lock.json", import.meta.url),
  outDir: new URL("../src/generated/", import.meta.url),
  updateLock,
  force: argv.includes("--force"),
});
if (updateLock) {
  console.log(`Pinned the Kaizen UI Foundations ${version} stylesheets in kui-styles.lock.json`);
}
console.log(`Wrote src/generated/kui.css from Kaizen UI Foundations ${version}`);
