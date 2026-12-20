import { readFileSync, writeFileSync } from "node:fs";
import { compile } from "./tokens-lib.mjs";

const tokens = JSON.parse(readFileSync(new URL("../design/tokens.json", import.meta.url), "utf8"));
writeFileSync(new URL("../src/styles/tokens.css", import.meta.url), compile(tokens));
