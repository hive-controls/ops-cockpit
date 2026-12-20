// What commandText puts in a copied command is run through bash and through PowerShell, on the hostile list: a quoted value
// reaches a program as exactly one argument holding exactly the value, and any other value is a placeholder that holds none
// of it. In cmd.exe, where a single quote is no quote, a quoted value runs that one program and nothing else: no second
// command, no redirection. Nothing here parses the command: the shells do. A shell that is not installed skips its part.
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterAll, describe, expect, it } from "vitest";
import { commandText } from "./text";

const HOSTILE = [
  "Release review",
  "Cafe\u0301 review of the plan",
  "a  b   c",
  "x\"; rm -rf ~ #",
  "$(id)",
  "`id`",
  "$env:PATH",
  "${HOME}",
  "%PATH%",
  "a;b",
  "a|b",
  "a&b",
  "a>b",
  "a^b",
  "50% done",
  "a & echo INJECTED",
  "a | echo INJECTED",
  "<script>alert(1)</script>",
  "~/x",
  "*",
  "!!",
  "back\\slash",
  "it's",
  "\u2018smart\u2019",
  "say \"hi\"",
  "line\nbreak",
  "tab\there",
  "bidi \u202Eevil\u202C",
  "zero\u200Bwidth",
  "-rf",
  "--help",
  "- not an option when quoted",
  "",
  "@(1+1)",
  "{x}",
  "# not a comment",
  "x".repeat(300),
];

const SHELLS: { name: string; run: (dir: string, line: string) => string | undefined }[] = [
  {
    name: "bash",
    run: (dir, line) => {
      writeFileSync(join(dir, "c.sh"), `${line}\n`, "utf8");
      const r = spawnSync("bash", ["c.sh"], { cwd: dir, encoding: "utf8" });
      return r.error ? undefined : r.stdout;
    },
  },
  {
    name: "PowerShell",
    run: (dir, line) => {
      writeFileSync(join(dir, "c.ps1"), `\uFEFF${line}\n`, "utf8");
      for (const exe of ["pwsh", "powershell"]) {
        const r = spawnSync(exe, ["-NoProfile", "-NonInteractive", "-File", "c.ps1"], { cwd: dir, encoding: "utf8" });
        if (!r.error) return r.stdout;
      }
      return undefined;
    },
  },
];

const dir = mkdtempSync(join(tmpdir(), "cmdtext-"));
// A program that prints its arguments as JSON with everything but ASCII escaped, so a console's encoding cannot change them.
writeFileSync(join(dir, "argv.cjs"), `console.log(JSON.stringify(process.argv.slice(2)).replace(/[^\\x20-\\x7e]/g, (c) => "\\\\u" + c.charCodeAt(0).toString(16).padStart(4, "0")));\n`);
afterAll(() => rmSync(dir, { recursive: true, force: true }));

const quoted = HOSTILE.filter((v) => commandText(v, "<name>") !== "<name>");
const refused = HOSTILE.filter((v) => commandText(v, "<name>") === "<name>");

describe("commandText on the hostile list", () => {
  it("quotes only what both shells read back unchanged, and refuses the rest", () => {
    expect(quoted).toContain("Release review");
    expect(quoted).toContain("$(id)"); // nothing expands inside single quotes: it is a plain name
    expect(refused).toEqual(expect.arrayContaining(["it's", "\u2018smart\u2019", "line\nbreak", "bidi \u202Eevil\u202C", "-rf", "--help", "", "x".repeat(300), "say \"hi\""]));
    // What cmd.exe acts on even inside single quotes.
    expect(refused).toEqual(expect.arrayContaining(["%PATH%", "a|b", "a&b", "a>b", "a^b", "50% done", "a & echo INJECTED", "a | echo INJECTED"]));
    for (const v of refused) expect(commandText(v, "<name>")).toBe("<name>");
  });

  for (const sh of SHELLS) {
    const have = (() => {
      try {
        return sh.run(dir, "node argv.cjs ok") !== undefined;
      } catch {
        return false;
      }
    })();
    describe.skipIf(!have)(sh.name, () => {
      for (const v of quoted) {
        it(`${JSON.stringify(v).slice(0, 50)} arrives as one argument, unchanged`, () => {
          const out = sh.run(dir, `node argv.cjs --name ${commandText(v, "<name>")}`)!;
          const got = JSON.parse(out.trim()) as string[];
          expect(got).toEqual(["--name", v]);
        });
      }
    });
  }

  const cmd = (line: string): string | undefined => {
    writeFileSync(join(dir, "c.cmd"), `@echo off\r\n${line}\r\n`, "utf8");
    // The full path: cmd.exe may be told not to look in the current directory (NoDefaultCurrentDirectoryInExePath).
    const r = spawnSync("cmd.exe", ["/d", "/c", join(dir, "c.cmd")], { cwd: dir, encoding: "utf8" });
    return r.error ? undefined : r.stdout;
  };
  const haveCmd = (() => {
    try {
      return process.platform === "win32" && cmd("node argv.cjs ok") !== undefined;
    } catch {
      return false;
    }
  })();
  describe.skipIf(!haveCmd)("cmd.exe", () => {
    for (const v of quoted.filter((q) => /^[\x20-\x7e]*$/.test(q))) {
      it(`${JSON.stringify(v).slice(0, 50)} runs the one program and nothing else`, () => {
        const lines = cmd(`node argv.cjs --name ${commandText(v, "<name>")}`)!.trim().split(/\r?\n/);
        expect(lines).toHaveLength(1);
        const got = JSON.parse(lines[0] ?? "") as string[];
        expect(got[0]).toBe("--name");
      });
    }
  });
});
