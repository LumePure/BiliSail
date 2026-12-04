import assert from "node:assert/strict";
import { access, readFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");

test("extension build uses the vendored shared UI and locale inputs", async () => {
  const build = await readFile(resolve(root, "scripts/build.mjs"), "utf8");

  assert.match(build, /resolve\(root, "build-inputs\/web\/shared"\)/);
  assert.match(build, /resolve\(root, "build-inputs\/i18n\/ui"\)/);
  assert.doesNotMatch(build, /\.\.\/src\/openbiliclaw\/(?:web\/shared|i18n\/ui)/);
  await access(resolve(root, "build-inputs/web/shared/agent-chat.js"));
  await access(resolve(root, "build-inputs/i18n/ui/en.json"));
});
