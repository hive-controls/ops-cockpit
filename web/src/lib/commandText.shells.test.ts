// What commandText puts in a copied command is run through bash and through PowerShell, on the hostile list: a quoted value
// reaches a program as exactly one argument holding exactly the value, and any other value is a placeholder that holds none
// of it. In cmd.exe, where a single quote is no quote, a quoted value runs that one program and nothing else: no second
// command, no redirection. Nothing here parses the command: the shells do.
//
// Each shell is probed once with a line only a working shell of that kind answers correctly; one that is missing or fails
// the probe skips its part, and the skip names what was found. On CI (the CI variable set) the shells the job is there to
// test are required instead, so a missing or unusable one fails: bash on Linux and macOS, PowerShell on Windows. On
// Windows, bash is Git's, looked for where Git installs it before the PATH; the WSL launcher (System32\bash.exe) is never
// used: it starts, but runs no bash unless a Linux distribution is installed.
import { spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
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

const dir = mkdtempSync(join(tmpdir(), "cmdtext-"));
// A program that prints its arguments as JSON with everything but ASCII escaped, so a console's encoding cannot change them.
writeFileSync(join(dir, "argv.cjs"), `console.log(JSON.stringify(process.argv.slice(2)).replace(/[^\\x20-\\x7e]/g, (c) => "\\\\u" + c.charCodeAt(0).toString(16).padStart(4, "0")));\n`);
afterAll(() => rmSync(dir, { recursive: true, force: true }));

const onCI = !!process.env.CI;
const spawn = (exe: string, args: string[]) => spawnSync(exe, args, { cwd: dir, encoding: "utf8", timeout: 60_000 });

/** Where bash is looked for: on Windows, Git's bash at its usual places and then the PATH, never the WSL launcher. */
function bashCandidates(): { use: string[]; refused: string[] } {
  if (process.platform !== "win32") return { use: ["bash"], refused: [] };
  const roots = [process.env.ProgramFiles, process.env["ProgramFiles(x86)"], process.env.LOCALAPPDATA && join(process.env.LOCALAPPDATA, "Programs")];
  const git = roots.filter((r): r is string => !!r).flatMap((r) => [join(r, "Git", "bin", "bash.exe"), join(r, "Git", "usr", "bin", "bash.exe")]);
  const onPath = (process.env.PATH ?? "").split(delimiter).filter(Boolean).map((d) => join(d, "bash.exe"));
  const windows = `${(process.env.SystemRoot ?? "C:\\Windows").toLowerCase()}\\`;
  const launcher = (p: string) => p.toLowerCase().startsWith(windows) || p.toLowerCase().includes("\\windowsapps\\");
  const found = [...new Set([...git, ...onPath].filter((p) => existsSync(p)))];
  return { use: found.filter((p) => !launcher(p)), refused: found.filter(launcher) };
}

/**
 * The first candidate that runs the probe and answers it as that shell would (its own first line, then `node argv.cjs
 * ok`'s), or why none did, naming each one tried and what it answered.
 */
function probe(candidates: string[], refused: string[], script: (line: string) => string[], first: string, proof: RegExp): { exe: string } | { why: string } {
  const tried = refused.map((p) => `${p} (the WSL launcher, never used)`);
  for (const exe of candidates) {
    const r = spawn(exe, script(`${first}\nnode argv.cjs ok`));
    const lines = (r.stdout ?? "").replace(/\r/g, "").trim().split("\n");
    if (!r.error && r.status === 0 && proof.test(lines[0] ?? "") && lines[1] === '["ok"]') return { exe };
    const what = r.error ? ((r.error as NodeJS.ErrnoException).code ?? r.error.message) : `status ${r.status ?? r.signal}, ${JSON.stringify(`${r.stdout}${r.stderr}`.replace(/\0/g, "").trim().slice(0, 160))}`;
    tried.push(`${exe} answered ${what}`);
  }
  return { why: tried.length ? tried.join("; ") : "none found" };
}

const bashScript = (line: string) => {
  writeFileSync(join(dir, "c.sh"), `${line}\n`, "utf8");
  return ["c.sh"];
};
const psScript = (line: string) => {
  writeFileSync(join(dir, "c.ps1"), `\uFEFF${line}\n`, "utf8");
  return ["-NoProfile", "-NonInteractive", "-File", "c.ps1"];
};
const bash = bashCandidates();
const SHELLS: { name: string; required: boolean; found: { exe: string } | { why: string }; script: (line: string) => string[] }[] = [
  {
    name: "bash",
    required: onCI && process.platform !== "win32",
    // Only bash sets BASH_VERSION, and only a shell does the arithmetic.
    found: probe(bash.use, bash.refused, bashScript, `printf 'bash %s %s\\n' "$BASH_VERSION" "$((6 * 7))"`, /^bash \d+\.\d+\S* 42$/),
    script: bashScript,
  },
  {
    name: "PowerShell",
    required: onCI && process.platform === "win32",
    found: probe(["pwsh", "powershell"], [], psScript, `Write-Output ("PowerShell {0} {1}" -f $PSVersionTable.PSVersion.Major, (6 * 7))`, /^PowerShell \d+ 42$/),
    script: psScript,
  },
];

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
    const f = sh.found;
    if ("why" in f) {
      if (sh.required)
        it(`${sh.name} is usable (required on CI on ${process.platform})`, () => {
          throw new Error(`no usable ${sh.name}: ${f.why}`);
        });
      else it.skip(`${sh.name} skipped, none usable: ${f.why}`, () => undefined);
      continue;
    }
    describe(`${sh.name} (${f.exe})`, () => {
      for (const v of quoted) {
        it(`${JSON.stringify(v).slice(0, 50)} arrives as one argument, unchanged`, () => {
          const out = spawn(f.exe, sh.script(`node argv.cjs --name ${commandText(v, "<name>")}`)).stdout;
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
