import { rm } from "node:fs/promises";
import { resolve } from "node:path";

const output = new Map([
  ["chrome", "dist"],
  ["firefox", "dist-firefox"],
  ["safari", "dist-safari"],
]).get(process.argv[2]);
if (!output) throw new Error("clean expects chrome, firefox, or safari");
await rm(resolve(import.meta.dirname, "..", output), { recursive: true, force: true });
