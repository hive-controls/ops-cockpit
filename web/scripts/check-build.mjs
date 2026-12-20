import { fileURLToPath } from "node:url";
import { checkDist } from "./check-lib.mjs";

const dir = fileURLToPath(new URL("../../internal/web/dist", import.meta.url));
const { problems, sizes } = checkDist(dir);
for (const s of sizes) console.log(`${s.file.padEnd(34)} raw ${String(s.raw).padStart(7)} B   gzip ${String(s.gzip).padStart(6)} B`);
if (problems.length) {
  console.error("\nbuild check FAILED:");
  for (const p of problems) console.error("  - " + p);
  process.exit(1);
}
console.log("\nbuild check passed: no inline style/script, no fixture data, no third-party origin, within size budget");
