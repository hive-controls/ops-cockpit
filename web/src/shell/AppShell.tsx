import { useEffect, useRef, useState, type ReactNode } from "react";
import { Link, useLocation } from "wouter";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { signOut } from "../api/session";
import { isFullMeta, metaKey } from "../api/meta";
import { CapabilityApprovals, CapabilityMemory, type Meta } from "../generated/cockpitapi";
import { usePendingApprovals, useRereadAtLifeEnd } from "../api/approvals";
import { Glyph } from "../components/Icon";
import { IconSprite } from "../components/Icon";
import { StatusBanner } from "../components/StatusBanner";
import { useLive } from "../live/LiveProvider";
import { LiveIndicator } from "./LiveIndicator";
import { modeLabel, ModeBadge } from "./ModeBadge";
import { offeredNav } from "./nav";
import { Preferences, ShortcutHelp } from "./Preferences";
import { GlobalSearch } from "./GlobalSearch";
import { SessionGate } from "./SessionGate";
import { isEditable, normaliseKey, registerGlobalShortcuts, shortcuts } from "../shortcuts/registry";
import { singleKeyShortcutsEnabled } from "../lib/prefs";
import { useShellFit } from "./useShellFit";
import { ApiError } from "../api/http";
import { signOutFailureFor } from "./SignIn";
import { CLICK_TARGET } from "../sw/logic";

type Dlg = "search" | "prefs" | "help" | null;

export function AppShell({ meta, loadedVersion, children }: { meta: Meta; loadedVersion: string | undefined; children: ReactNode }) {
  const [location, navigate] = useLocation();
  const qc = useQueryClient();
  const live = useLive();
  const [dialog, setDialog] = useState<Dlg>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  const menuBtn = useRef<HTMLButtonElement>(null);
  const shellRef = useRef<HTMLDivElement>(null);
  const headerRef = useRef<HTMLElement>(null);
  const navRef = useRef<HTMLElement>(null);
  // Roomy or tight, and the numbers every sticky offset derives from (--shell-head, --shell-nav): useShellFit.
  useShellFit(shellRef, headerRef, navRef);
  const memoryOffered = (meta.capabilities ?? []).includes(CapabilityMemory);
  // The Approvals dot (never a count): the pending list, refetched on an `approvals` wake, on stream resume, and when the
  // earliest pending request runs out of time (no wake arrives for that). Not read at all without the capability.
  const approvalsOffered = (meta.capabilities ?? []).includes(CapabilityApprovals);
  const pendingApprovals = usePendingApprovals(approvalsOffered);
  useRereadAtLifeEnd(approvalsOffered ? pendingApprovals.data : undefined);
  const approvalsWaiting = approvalsOffered && (pendingApprovals.data?.length ?? 0) > 0;

  // Web push (it needs approvals): the worker is registered on load when the server offers it, with no prompt, and a tap
  // on a notification brings up the Approvals view. The code loads on demand (push/boot.ts).
  useEffect(() => {
    if (!approvalsOffered) return;
    let ended = false;
    let stop: (() => void) | undefined;
    void import("../push/boot")
      .then((m) => m.startPush(qc, () => navigate(CLICK_TARGET)))
      .then((s) => (ended ? s() : (stop = s)))
      .catch(() => undefined);
    return () => {
      ended = true;
      stop?.();
    };
  }, [approvalsOffered, qc, navigate]);

  // <title> carries the mode (SH-4).
  useEffect(() => {
    document.title = `Cockpit — ${modeLabel(meta.mode, window.location.host)}`;
  }, [meta.mode]);

  // Focus moves to the page h1 after a route change (X-14), not on first load.
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    const h = document.querySelector<HTMLElement>("main [data-route-heading]") ?? document.querySelector<HTMLElement>("main h1");
    h?.focus();
  }, [location]);

  // Global shortcuts, from the one registry.
  useEffect(() => {
    registerGlobalShortcuts();
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing) return;
      const key = normaliseKey(e);
      const s = shortcuts().find((x) => x.scope === "global" && x.key === key);
      if (!s) return;
      if (s.singleKey && (isEditable(e.target) || !singleKeyShortcutsEnabled())) return;
      if (document.querySelector("dialog[open]")) return;
      e.preventDefault();
      setDialog(key === "?" ? "help" : "search");
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  // Esc closes the account menu and returns focus to its button.
  useEffect(() => {
    if (!menuOpen) return;
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.code === "Escape") {
        setMenuOpen(false);
        menuBtn.current?.focus();
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [menuOpen]);

  const out = useMutation({
    // This browser's push subscription goes first: after sign-out the person routes that remove it are closed.
    mutationFn: async () => {
      if (approvalsOffered) await import("../push/boot").then((m) => m.forgetThisDevice()).catch(() => undefined);
      return signOut();
    },
    onSettled: async (_d, err) => {
      // A 401 here means the session was already gone: the outcome is the same.
      if (err && !(err instanceof ApiError && err.status === 401)) return;
      // The short meta shows the sign-in page and unmounts every view; only then
      // is everything private that was cached dropped.
      await qc.refetchQueries({ queryKey: metaKey });
      qc.removeQueries({ predicate: (q) => q.queryKey[0] !== metaKey[0] });
    },
  });

  const nav = offeredNav(meta.capabilities);
  const newVersion = loadedVersion !== undefined && isFullMeta(meta) && meta.server_version !== loadedVersion;
  const s = live.snapshot;

  return (
    <div className="shell" ref={shellRef}>
      <a href="#main" className="skip-link">
        Skip to content
      </a>
      <IconSprite />
      <header ref={headerRef} className="shell__header">
        <span className="brand">Cockpit</span>
        <ModeBadge mode={meta.mode} />
        <button type="button" className="btn btn--quiet shell__search" onClick={() => setDialog("search")} aria-keyshortcuts="/ Control+K Meta+K">
          <Glyph name="search" />
          <span className="btn__text">Search</span>
        </button>
        <LiveIndicator />
        <div className="menu-host">
          <button ref={menuBtn} type="button" className="btn btn--quiet" aria-expanded={menuOpen} aria-controls="account-menu" aria-label="Account menu" onClick={() => { out.reset(); setMenuOpen((o) => !o); }}>
            <Glyph name="menu" />
            <span className="btn__text">Menu</span>
          </button>
          {menuOpen ? (
            <div id="account-menu" className="popover popover--right" role="group" aria-label="Account">
              <p className="muted">Signed in</p>
              <button type="button" className="btn btn--block" onClick={() => { setMenuOpen(false); setDialog("prefs"); }}>
                Preferences
              </button>
              <button type="button" className="btn btn--block" onClick={() => { setMenuOpen(false); setDialog("help"); }}>
                Keyboard shortcuts
              </button>
              <button type="button" className="btn btn--block" disabled={out.isPending} onClick={() => out.mutate()}>
                {out.isPending ? "Signing out…" : "Sign out"}
              </button>
              {out.isError && !(out.error instanceof ApiError && out.error.status === 401) ? (
                <p className="field__error" role="alert">
                  <Glyph name="error" /> {signOutFailureFor(out.error)}
                </p>
              ) : null}
            </div>
          ) : null}
        </div>
      </header>
      <nav className="shell__nav" aria-label="Primary" ref={navRef}>
        <ul>
          {nav.map((n) => {
            const current = location === n.path || location.startsWith(n.path + "/");
            return (
              <li key={n.id}>
                <Link href={n.path} aria-current={current ? "page" : undefined} className="nav__link" aria-label={n.id === "approvals" && approvalsWaiting ? "Approvals, requests waiting" : undefined}>
                  <Glyph name={n.glyph} />
                  <span className="nav__label">{n.label}</span>
                  {n.id === "approvals" && approvalsWaiting ? <span className="nav__dot" aria-hidden="true" /> : null}
                </Link>
              </li>
            );
          })}
        </ul>
        {nav.length === 0 ? <p className="muted nav__none">This server offers no views.</p> : null}
      </nav>
      <div className="shell__body">
        {s.state === "paused" || s.state === "offline" ? (
          <StatusBanner
            tone={s.state === "offline" ? "danger" : "warn"}
            glyph={s.state === "offline" ? "offline" : "paused"}
            actions={
              <button type="button" className="btn" onClick={() => live.refreshNow()}>
                Refresh now
              </button>
            }
          >
            {s.state === "offline"
              ? "Offline — the server cannot be reached. Views show what loaded last."
              : `Live updates paused — refreshing every ${s.refreshEverySec} seconds.`}
          </StatusBanner>
        ) : null}
        {newVersion ? (
          <StatusBanner
            tone="info"
            glyph="info"
            actions={
              <button type="button" className="btn" onClick={() => window.location.reload()}>
                Reload
              </button>
            }
          >
            A new version of this app is available.
          </StatusBanner>
        ) : null}
        <main id="main" className="shell__main">
          {children}
        </main>
      </div>
      {dialog === "search" ? <GlobalSearch onClose={() => setDialog(null)} memoryOffered={memoryOffered} /> : null}
      {dialog === "prefs" ? <Preferences onClose={() => setDialog(null)} /> : null}
      {dialog === "help" ? <ShortcutHelp onClose={() => setDialog(null)} /> : null}
      <SessionGate />
    </div>
  );
}
