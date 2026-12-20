// The Node version is pinned in one place: .node-version at the repository
// root (CI's setup-node reads the same file). Fail early on a mismatch.
import { readFileSync } from "node:fs";

const want = readFileSync(new URL("../../.node-version", import.meta.url), "utf8").trim().replace(/^v/, "");
const have = process.versions.node;
const wantMajor = want.split(".")[0];
if (have.split(".")[0] !== wantMajor) {
  console.error(`Node ${wantMajor}.x is required (see .node-version); this is ${have}.`);
  process.exit(1);
}
