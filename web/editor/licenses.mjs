// Appends the licence texts of the bundled packages, so they travel with the script.
import { appendFileSync, existsSync, readFileSync, readdirSync } from "node:fs";

const lock = JSON.parse(readFileSync("package-lock.json", "utf8"));
const texts = new Map();
const missing = [];
for (const [path, p] of Object.entries(lock.packages)) {
  if (!path || p.dev || p.optional || !existsSync(path)) continue;
  const name = path.split("node_modules/").pop();
  const file = readdirSync(path).find((f) => /^licen[cs]e/i.test(f));
  if (!file) { missing.push(`${name} (${p.license})`); continue; }
  const text = readFileSync(`${path}/${file}`, "utf8").trim().replaceAll("*/", "* /");
  texts.set(text, [...(texts.get(text) || []), name]);
}
let out = "\n/*! Licences of bundled packages\n";
for (const [text, names] of texts) out += `\n== ${names.join(", ")}\n\n${text}\n`;
if (missing.length) out += `\n== Licence named in package metadata: ${missing.join(", ")}\n`;
appendFileSync("../../internal/admin/static/editor.js", out + "*/\n");
console.log(texts.size, "licence texts;", missing.length, "without a file");
