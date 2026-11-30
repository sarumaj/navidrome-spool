// SPDX-License-Identifier: GPL-3.0-or-later
// Parses every ```mermaid block of the Markdown files given as arguments with mermaid.parse,
// in jsdom (Mermaid's CLI would need a browser). Exits 1 when one does not parse.
import { readFileSync } from "node:fs";
import { JSDOM } from "jsdom";

const dom = new JSDOM("");
globalThis.window = dom.window;
globalThis.document = dom.window.document;
const mermaid = (await import("mermaid")).default;

let failed = 0;
for (const file of process.argv.slice(2)) {
  const blocks = readFileSync(file, "utf8").matchAll(/^```mermaid\n([\s\S]*?)^```/gm);
  for (const block of blocks) {
    const line = readFileSync(file, "utf8").slice(0, block.index).split("\n").length;
    try {
      await mermaid.parse(block[1]);
    } catch (error) {
      console.log(`::error file=${file},line=${line}::${String(error.message).split("\n")[0]}`);
      failed = 1;
    }
  }
}
process.exit(failed);
