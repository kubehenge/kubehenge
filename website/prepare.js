import { execFileSync } from "node:child_process";
import { copyFileSync, cpSync, mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const site = dirname(fileURLToPath(import.meta.url));
const docs = join(site, "..", "docs");
const pages = join(site, "docs");

const descriptionLength = 200;

function description(markdown) {
  const lines = markdown.split("\n");
  const start = lines.findIndex((line, i) => i > 0 && line.trim() !== "" && !/^(?:#|[-*>|]|\d+\.|```|<)/u.test(line));
  if (start === -1) {
    return undefined;
  }
  const end = lines.findIndex((line, i) => i > start && line.trim() === "");
  const text = lines
    .slice(start, end === -1 ? undefined : end)
    .join(" ")
    .replaceAll(/\[([^\]]*)\]\([^)]*\)/gu, "$1")
    .replaceAll(/[`*_]/gu, "")
    .replaceAll(/\s+/gu, " ")
    .trim();
  const sentences = text.match(/.+?[.!?](?=\s|$)/gu) ?? [text];
  let kept = sentences[0].trim();
  for (const s of sentences.slice(1)) {
    if (kept.length + s.length > descriptionLength) {
      break;
    }
    kept += s;
  }
  return kept.trim();
}

function withUnreleased(markdown) {
  const lines = execFileSync("sh", [join(site, "..", "scripts", "changelog.sh"), "unreleased"], {
    encoding: "utf8",
  }).trim();
  const heading = "## [Unreleased]\n";
  if (!markdown.includes(heading)) {
    throw new Error("docs/changelog.md has no '## [Unreleased]' heading");
  }
  return lines === "" ? markdown : markdown.replace(heading, () => `${heading}\n${lines}\n`);
}

rmSync(pages, { recursive: true, force: true });
mkdirSync(pages);
for (const name of readdirSync(docs)) {
  if (name.endsWith(".md")) {
    const source = readFileSync(join(docs, name), "utf8");
    const markdown = name === "changelog.md" ? withUnreleased(source) : source;
    const said = description(markdown);
    // JSON's quoting is valid YAML, whatever the sentence holds.
    const front = said === undefined ? "" : `---\ndescription: ${JSON.stringify(said)}\n---\n\n`;
    writeFileSync(join(pages, name), front + markdown);
  }
}
cpSync(join(docs, "images"), join(pages, "images"), { recursive: true });
mkdirSync(join(site, "public"), { recursive: true });
copyFileSync(join(site, "..", "web", "src", "logo.svg"), join(site, "public", "logo.svg"));
