import { test, type BrowserContext, type Page } from "@playwright/test";
import { TLS_SHIFT } from "./tlsFront.mjs";

/**
 * Where a spec's server answers. The WebKit project reaches every server at https through tlsFront.mjs; its servers sit
 * TLS_SHIFT ports above Chromium's, which keeps testing plain-HTTP loopback, so both projects run in one invocation.
 */
export const tls = () => test.info().project.metadata?.tls === true;
export const origin = (offset = 0) => `${tls() ? "https" : "http"}://127.0.0.1:${Number(process.env.COCKPIT_E2E_PORT) + offset + (tls() ? TLS_SHIFT : 0)}`;
/** `test.use(serverAt(n))`: the spec's baseURL is origin(n) of the project that runs it. */
// eslint-disable-next-line no-empty-pattern -- Playwright reads the fixtures a function needs from this pattern
export const serverAt = (offset: number) => ({ baseURL: async ({}, provide: (url: string) => Promise<void>) => provide(origin(offset)) });

const webkit = (context: BrowserContext) => context.browser()?.browserType().name() === "webkit";

/**
 * Moves focus to the next control, links included, as a keyboard user does: Safari's Tab skips links unless "Press Tab
 * to highlight each item" is on, and Option-Tab reaches them; Playwright's WebKit does the same.
 */
export const nextControl = (page: Page) => page.keyboard.press(webkit(page.context()) ? "Alt+Tab" : "Tab");

/** Whether this browser moves keyboard focus to a link at all: Playwright's WebKit on Windows does not, with any key. */
export async function reachesLinks(page: Page) {
  const probe = await page.context().newPage();
  await probe.setContent('<button type="button">a</button><a href="#b">b</a>');
  await probe.focus("button");
  await nextControl(probe);
  const reached = await probe.evaluate(() => document.activeElement?.tagName === "A");
  await probe.close();
  return reached;
}

/** Lets pages read and write the clipboard, with the permissions the engine knows (WebKit has no clipboard-write). */
export const grantClipboard = (context: BrowserContext) => context.grantPermissions(webkit(context) ? ["clipboard-read"] : ["clipboard-read", "clipboard-write"]);

/** Records every CSP violation (DOM event and console) on the page. */
export async function watchCsp(page: Page) {
  const consoleErrors: string[] = [];
  page.on("console", (m) => {
    if (m.type() === "error" || /content security policy|refused to/i.test(m.text())) consoleErrors.push(`${m.type()}: ${m.text()}`);
  });
  page.on("pageerror", (e) => consoleErrors.push(`pageerror: ${e.message}`));
  await page.addInitScript(() => {
    (window as unknown as { __csp: string[] }).__csp = [];
    document.addEventListener("securitypolicyviolation", (e) => {
      (window as unknown as { __csp: string[] }).__csp.push(`${e.violatedDirective} blocked ${e.blockedURI || "inline"}`);
    });
  });
  return {
    consoleErrors,
    violations: () => page.evaluate(() => (window as unknown as { __csp: string[] }).__csp),
  };
}
