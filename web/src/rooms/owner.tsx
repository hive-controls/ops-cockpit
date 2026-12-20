// What every owner control shares (UI spec 7, H6): it is offered only when the
// server advertises `rooms.owner`; a write is never optimistic, so the control
// says Pending until the refetch that follows has answered; a refusal is shown
// in words next to the control and changes nothing on the screen; and nothing
// retries a write by itself.
import { createContext, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ApiError, NetworkError } from "../api/http";
import { roomsKey } from "../api/rooms";
import { Glyph } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { useCopy } from "../components/CopyButton";
import type { RoomOwnerResponse } from "../generated/cockpitapi";

/** True when the server advertises `rooms.owner`. Without it the view reads and never writes. */
export const OwnerContext = createContext(false);
export const useOwnerEnabled = (): boolean => useContext(OwnerContext);
/** True when the server advertises `rooms.invites` (contract 1.7): invites, the lead, and seat turns up to 30. */
export const InvitesContext = createContext(false);
export const useInvitesEnabled = (): boolean => useContext(InvitesContext);
/**
 * What contract 1.8 added, each on only when the server advertises it: the owner's `@all` (rooms.all), shown names
 * (rooms.alias) and timed discussions (rooms.discussion). With one off, its part of the screen is as it was before.
 */
export interface RoomFeatures {
  all: boolean;
  alias: boolean;
  discussion: boolean;
}
export const NO_ROOM_FEATURES: RoomFeatures = { all: false, alias: false, discussion: false };
export const RoomFeaturesContext = createContext<RoomFeatures>(NO_ROOM_FEATURES);
export const useRoomFeatures = (): RoomFeatures => useContext(RoomFeaturesContext);

interface Options<V> {
  /** What a screen reader hears when the action is done and the screen shows it. */
  done?: (res: RoomOwnerResponse, vars: V) => string | undefined;
}

/**
 * Where focus goes when the control that had it is gone (a row removed, a popover closed, a dialog dismissed): the
 * heading of the region the control was in (marked data-owner-home inside data-owner-region), else the room's own
 * heading. One rule for every owner action, so none has to move focus itself (X-14, CR-6).
 */
function recoverFocus(region: Element | null) {
  window.setTimeout(() => {
    const a = document.activeElement;
    if (a && a !== document.body && a.isConnected) return; // focus is somewhere real: leave it
    const home = (region?.isConnected ? region.querySelector<HTMLElement>("[data-owner-home]") : null) ?? document.querySelector<HTMLElement>("main [data-route-heading]");
    home?.focus({ preventScroll: true });
  }, 50);
}

/**
 * One owner action. The mutation stays pending until the rooms queries on screen have refetched, so what the control
 * says "done" about is what the page shows. Any refusal also refetches: a 409 means the room is not as it was drawn.
 */
export function useOwnerAction<V>(call: (vars: V) => Promise<RoomOwnerResponse>, opts: Options<V> = {}) {
  const qc = useQueryClient();
  const announce = useAnnounce();
  const region = useRef<Element | null>(null);
  return useMutation<RoomOwnerResponse, unknown, V>({
    mutationFn: call,
    onMutate: () => {
      region.current = document.activeElement?.closest("[data-owner-region]") ?? null;
    },
    onSuccess: async (res, vars) => {
      await qc.invalidateQueries({ queryKey: roomsKey });
      const say = opts.done?.(res, vars);
      if (say) announce(say);
      recoverFocus(region.current);
    },
    onError: (e) => {
      if (e instanceof ApiError && (e.status === 409 || e.status === 404)) void qc.invalidateQueries({ queryKey: roomsKey });
    },
  });
}

/**
 * What a refusal says, in words an owner can act on: what failed, what was changed (nothing), and what to do. The
 * server's own hint, when it sent one, is shown as it came.
 */
export function failureWords(error: unknown, conflict?: string, refused?: string): { title: string; detail: string | undefined; hint?: string } {
  if (error instanceof ApiError) {
    const words = failureTitle(error, conflict, refused);
    const hint = error.body?.hint?.trim();
    return hint && error.status !== 401 ? { ...words, hint } : words;
  }
  if (error instanceof NetworkError) return { title: "Could not reach the server.", detail: "The action may not have happened: check the room before trying again." };
  return { title: "The action failed.", detail: error instanceof Error ? error.message : undefined };
}

function failureTitle(error: ApiError, conflict: string | undefined, refused: string | undefined): { title: string; detail: string | undefined } {
  const server = error.body?.error || undefined;
  switch (error.status) {
    case 401:
      return { title: "Your session ended, so nothing was changed.", detail: "Sign in again, then repeat the action." };
    case 403:
      return { title: refused ?? "Your session cannot change rooms.", detail: server };
    case 404:
      return { title: "That room, seat or request no longer exists. Nothing was changed.", detail: server };
    case 409:
      return { title: conflict ?? "This room changed. Review and try again.", detail: server };
    case 413:
      return { title: "That is too long for the server. Nothing was changed.", detail: server };
    case 429:
    case 503:
      return { title: "The server is busy. Nothing was changed.", detail: error.retryAfterSec ? `Try again in ${error.retryAfterSec} s.` : (server ?? "Try again shortly.") };
    default:
      return { title: `The server refused (${error.status}). Nothing was changed.`, detail: server };
  }
}

/** The refusal of an owner action, beside the control that asked. `refused` is what a 403 means for this action. */
export function OwnerFailure({ error, conflict, refused }: { error: unknown; conflict?: string; refused?: string }) {
  if (error === null || error === undefined) return null;
  const f = failureWords(error, conflict, refused);
  return (
    <p className="field__error owner-failure" role="alert">
      <Glyph name="error" />
      <span>
        {f.title}
        {f.detail ? <span className="owner-failure__detail"> {f.detail}</span> : null}
        {f.hint ? <span className="owner-failure__hint"> {f.hint}</span> : null}
      </span>
    </p>
  );
}

/** A button that says Pending… while its action is not yet confirmed by a refetch (H6). */
export function PendingButton({
  pending,
  children,
  className = "btn",
  ...rest
}: { pending: boolean; children: ReactNode; className?: string } & Omit<React.ButtonHTMLAttributes<HTMLButtonElement>, "className" | "children">) {
  return (
    <button type="button" {...rest} className={className} disabled={rest.disabled || pending} aria-busy={pending || undefined}>
      {pending ? "Pending…" : children}
    </button>
  );
}

export const CONFIRM_WINDOW_MS = 5000;

/**
 * Remove → Confirm remove: the first press arms the button for five seconds, the second does it, Esc or the wait
 * disarms it (D-j). Focus stays on the button throughout, and leaving it does not disarm: a keyboard user may look at
 * the page before confirming; only the wait or Esc ends it.
 */
export function TwoStepButton({ label, confirmLabel, onConfirm, pending, disabled, describe }: { label: string; confirmLabel: string; onConfirm: () => void; pending: boolean; disabled?: boolean; describe: string }) {
  const [armed, setArmed] = useState(false);
  const announce = useAnnounce();
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const disarm = () => {
    clearTimeout(timer.current);
    setArmed(false);
  };
  return (
    <button
      type="button"
      className={`btn${armed ? " btn--danger" : ""}`}
      disabled={disabled || pending}
      aria-busy={pending || undefined}
      onClick={() => {
        if (armed) {
          disarm();
          onConfirm();
          return;
        }
        setArmed(true);
        announce(`${describe}: press ${confirmLabel} within ${CONFIRM_WINDOW_MS / 1000} seconds to confirm.`);
        timer.current = setTimeout(() => setArmed(false), CONFIRM_WINDOW_MS);
      }}
      onKeyDown={(e) => {
        if (armed && e.key === "Escape") {
          e.preventDefault();
          e.stopPropagation();
          disarm();
        }
      }}
    >
      {pending ? "Pending…" : armed ? confirmLabel : label}
    </button>
  );
}

/**
 * "Copy as command": copies exactly the command it names, which is also its accessible name (CR-5). `compact` shows
 * the glyph alone (the command is its tooltip and accessible name), for the dense places: a prompt, the composer.
 */
export function CopyAsCommand({ command, compact = false }: { command: string; compact?: boolean }) {
  const copy = useCopy("command");
  return (
    <button type="button" className={`btn btn--quiet btn--icon btn--small${compact ? " btn--glyph" : ""}`} onClick={() => void copy(command)} aria-label={`Copy as command: ${command}`} title={`Copy as command: ${command}`}>
      <Glyph name="copy" />
      <span className={compact ? "visually-hidden" : "btn__text"}>Copy as command</span>
    </button>
  );
}
