// Build-time checks on the built app (UI spec 1.5 CSP-ready build, 1.6 X-8,
// section 13 size budget). Pure over a directory so tests can aim it at
// synthetic builds as negative controls.
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { gzipSync } from "node:zlib";

/** Every fixture used by tests carries this marker; none may reach the bundle. */
export const FIXTURE_MARKER = "cockpit-fixture";

/** gzip budgets, in bytes (UI spec section 13). */
export const BUDGET = { jsInitial: 120 * 1024, jsRoute: 40 * 1024, css: 25 * 1024 };

// Hosts that appear in library code as namespaces or error-message links and
// are never fetched.
const INERT_HOSTS = new Set(["www.w3.org", "react.dev", "reactjs.org", "fb.me"]);

function walk(dir) {
  const out = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) out.push(...walk(p));
    else out.push(p);
  }
  return out;
}

export function checkDist(dir) {
  const problems = [];
  const sizes = [];
  let files;
  try {
    files = walk(dir).filter((f) => !f.endsWith(".gitkeep"));
  } catch {
    return { problems: [`no build output at ${dir}`], sizes };
  }
  if (!files.some((f) => f.endsWith("index.html"))) problems.push("no index.html in the build output");
  for (const f of files) {
    const rel = relative(dir, f).replaceAll("\\", "/");
    const buf = readFileSync(f);
    const text = buf.toString("utf8");
    const gz = gzipSync(buf).length;
    sizes.push({ file: rel, raw: buf.length, gzip: gz });
    const bad = (m) => problems.push(`${rel}: ${m}`);

    if (text.includes(FIXTURE_MARKER)) bad(`contains the fixture marker "${FIXTURE_MARKER}" (test data in the production bundle)`);

    if (rel.endsWith(".html")) {
      if (/<style[\s>]/i.test(text)) bad("has a <style> element (CSP style-src 'self')");
      if (/\sstyle\s*=/i.test(text)) bad("has an inline style= attribute (CSP style-src 'self')");
      if (/<script(?![^>]*\ssrc=)[^>]*>/i.test(text)) bad("has an inline <script> (CSP script-src 'self')");
      if (/\son[a-z]+\s*=/i.test(text)) bad("has an inline event-handler attribute");
      for (const m of text.matchAll(/(?:src|href)\s*=\s*"(https?:)?\/\/([^/"]+)/gi)) bad(`references a third-party origin: ${m[2]}`);
    }
    if (rel.endsWith(".js")) {
      // Code that would inject a <style> element or write a style attribute as markup.
      if (/<style[\s>]/i.test(text)) bad("contains a <style> tag literal (an injected stylesheet would violate the CSP)");
      if (/["'`]\s*<[a-z]+[^>]*\sstyle\s*=/i.test(text)) bad("contains markup with a style= attribute");
      if (/\.setAttribute\(\s*["']style["']/.test(text)) bad("calls setAttribute('style', …)");
      if (/insertAdjacentHTML|document\.write\(/.test(text)) bad("uses insertAdjacentHTML or document.write");
      for (const m of text.matchAll(/https?:\/\/([a-z0-9.-]+)/gi)) {
        if (!INERT_HOSTS.has(m[1].toLowerCase())) bad(`mentions a third-party origin: ${m[1]}`);
      }
    }
    if (rel.endsWith(".css")) {
      if (/@import/i.test(text)) bad("uses @import");
      if (/url\(\s*["']?(?:https?:)?\/\//i.test(text)) bad("loads a third-party resource");
      if (/@font-face/i.test(text)) bad("declares a web font (the spec allows system fonts only)");
    }
  }
  const js = sizes.filter((s) => s.file.endsWith(".js") && s.file.startsWith("assets/"));
  const css = sizes.filter((s) => s.file.endsWith(".css"));
  // The initial route is what index.html loads (scripts and module preloads); every other chunk is a route loaded on
  // demand, with a budget of its own (UI spec section 13).
  const html = files.filter((f) => f.endsWith("index.html")).map((f) => readFileSync(f, "utf8")).join("\n");
  const initial = new Set([...html.matchAll(/(?:src|href)\s*=\s*"\/(assets\/[^"]+\.js)"/gi)].map((m) => m[1]));
  const jsGz = js.filter((s) => initial.has(s.file)).reduce((n, s) => n + s.gzip, 0);
  const cssGz = css.reduce((n, s) => n + s.gzip, 0);
  if (jsGz > BUDGET.jsInitial) problems.push(`initial JS is ${jsGz} bytes gzipped, over the ${BUDGET.jsInitial} budget`);
  for (const s of js) if (!initial.has(s.file) && s.gzip > BUDGET.jsRoute) problems.push(`${s.file}: route chunk is ${s.gzip} bytes gzipped, over the ${BUDGET.jsRoute} budget`);
  if (cssGz > BUDGET.css) problems.push(`CSS is ${cssGz} bytes gzipped, over the ${BUDGET.css} budget`);
  return { problems, sizes };
}
