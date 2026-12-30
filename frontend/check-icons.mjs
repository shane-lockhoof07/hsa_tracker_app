// Every icon the app names must be in src/icons.js, or it shows as nothing.
// Runs before each build.
import { readdirSync, readFileSync } from "node:fs";

const src = new URL("./src/", import.meta.url);
const named = (text) => new Set(text.match(/\bmdi-[a-z0-9-]+/g));

const listed = named(readFileSync(new URL("icons.js", src), "utf8").split("const paths")[1]);
const used = new Set();
for (const file of readdirSync(src, { recursive: true })) {
  if (!/\.(vue|js)$/.test(file) || file === "icons.js") continue;
  for (const icon of named(readFileSync(new URL(file.replaceAll("\\", "/"), src), "utf8"))) used.add(icon);
}
const missing = [...used].filter((i) => !listed.has(i));
const unused = [...listed].filter((i) => !used.has(i));
if (!used.size || missing.length) {
  console.error(`Icons missing from src/icons.js: ${missing.join(", ") || "found none at all"}`);
  process.exit(1);
}
if (unused.length) console.warn(`Icons nothing uses: ${unused.join(", ")}`);
