// The Notifications panel of the Approvals view (design sections 1.3, 1.4 and 7): this device's state in words, the
// button that turns notifications on, "Send a test", "Turn off on this device", and the server's other devices, each
// with Remove. A notification only says a request waits; nothing here or in the worker can approve anything.
import { useCallback, useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, NetworkError } from "../api/http";
import { devicesKey, putSubscription, removeDevice, sendTest, serverKeyKey, useDevices, useServerKey, type PushDevice, type WebPushKey } from "../api/webpush";
import { Glyph, type GlyphName } from "../components/Icon";
import { DateTime } from "../components/Time";
import { getPushDevice, setPushDevice } from "../lib/prefs";
import { formatDateTime, parseTime } from "../lib/time";
import { clock } from "../sw/logic";
import { closeStale, getSubscription, madeWithKey, permission, register, subscribe, subscriptionParts, support, unsubscribe, useRegistration } from "./browser";
import { deviceWords, panelState, panelText, type PanelState } from "./model";

/** "14:02" in the device's own time, or undefined for a value that is not a time. */
const hhmm = (iso: string) => {
  const t = parseTime(iso);
  return t === null ? undefined : clock(t);
};

const glyphOf = (s: PanelState): GlyphName | undefined => {
  switch (s.kind) {
    case "loading":
    case "checking":
      return undefined;
    case "server-off":
    case "key-error":
    case "home-screen-needed":
    case "unsupported":
    case "worker-failed":
      return "mech-absent";
    case "armed":
      return "mech-armed";
    case "live":
      return "mech-live";
    default:
      return "mech-inert";
  }
};

/** A failed request, in one plain clause. */
function why(e: unknown): string {
  if (e instanceof NetworkError) return "the server could not be reached";
  if (e instanceof ApiError) return `the server answered ${e.status}${e.body?.error ? `: ${e.body.error}` : ""}`;
  return e instanceof Error && e.name ? `the browser reported ${e.name}` : "an unexpected error";
}

type Stored = { ok: true; device: PushDevice } | { ok: false; keyChanged: true } | { ok: false; keyChanged: false; error: unknown };

/** Sends this browser's subscription to the server (idempotent), naming the id it replaces, if any. */
async function store(sub: PushSubscription, key: WebPushKey): Promise<Stored> {
  const parts = subscriptionParts(sub);
  if (!parts) return { ok: false, keyChanged: false, error: new Error("the browser gave no keys for its subscription") };
  const replaces = getPushDevice();
  try {
    const device = await putSubscription({ ...parts, key_id: key.key_id, ...(replaces ? { replaces } : {}) });
    setPushDevice(device.id);
    return { ok: true, device };
  } catch (e) {
    if (e instanceof ApiError && e.status === 409 && e.body?.error?.startsWith("key_id")) return { ok: false, keyChanged: true };
    return { ok: false, keyChanged: false, error: e };
  }
}

/**
 * `waiting` is the set of request ids the pending list holds (undefined until it loaded): an approval notification for
 * any other request is closed, since no push says that a request was answered or ran out.
 */
export function NotificationsPanel({ waiting }: { waiting: ReadonlySet<string> | undefined }) {
  const qc = useQueryClient();
  const key = useServerKey(true);
  const [sup] = useState(support);
  const worker = useRegistration();
  const [perm, setPerm] = useState(permission);
  const [sub, setSub] = useState<PushSubscription | null | undefined>(undefined);
  const [keyChanged, setKeyChanged] = useState(false);
  const [device, setDevice] = useState<{ d: PushDevice; at: number } | undefined>(undefined);
  const [storedAt, setStoredAt] = useState(0);
  const [storeFailed, setStoreFailed] = useState(false);
  const [fastUntil, setFastUntil] = useState(0);
  const [note, setNote] = useState("");
  const [testWait, setTestWait] = useState(0);
  const [busy, setBusy] = useState<"turn-on" | "test" | "turn-off" | "remove" | undefined>(undefined);
  const stateRef = useRef<HTMLParagraphElement>(null);
  const keyData = key.data ?? undefined;
  const reg = worker.status === "ready" ? worker.reg : undefined;
  const devices = useDevices(!!keyData, fastUntil);

  // The shell registers the worker on load; this covers a server that started offering web push while the page was open.
  useEffect(() => {
    if (keyData && sup === "supported") register();
  }, [keyData, sup]);

  const applyStored = useCallback(
    async (s: PushSubscription, r: Stored) => {
      if (r.ok) {
        setDevice({ d: r.device, at: Date.now() });
        setStoredAt(Date.now());
        setStoreFailed(false);
        void qc.invalidateQueries({ queryKey: devicesKey });
        return;
      }
      if (r.keyChanged) {
        // Made with a key the server no longer has: it can never be sent to. The next tap subscribes with the new key.
        await unsubscribe(s).catch(() => undefined);
        setSub(null);
        setKeyChanged(true);
        void qc.invalidateQueries({ queryKey: serverKeyKey });
        return;
      }
      setStoreFailed(true);
      setNote(`The server did not store this browser's subscription: ${why(r.error)}.`);
    },
    [qc],
  );

  // Every time the view opens: read this browser's subscription and send it again (iOS has no event for a changed one).
  useEffect(() => {
    if (!reg || !keyData) return;
    let gone = false;
    void (async () => {
      const s = await getSubscription(reg);
      if (gone) return;
      if (!s) return setSub(null);
      if (madeWithKey(s, keyData.public_key) === false) {
        await unsubscribe(s).catch(() => undefined);
        if (!gone) {
          setSub(null);
          setKeyChanged(true);
        }
        return;
      }
      setSub(s);
      const r = await store(s, keyData);
      if (!gone) await applyStored(s, r);
    })().catch(() => {
      if (!gone) setSub(null);
    });
    return () => {
      gone = true;
    };
  }, [reg, keyData, applyStored]);

  useEffect(() => {
    if (reg && waiting) void closeStale(reg, waiting).catch(() => undefined);
  }, [reg, waiting]);

  useEffect(() => {
    if (!testWait) return;
    // "Send a test" waits as long as the server said (or 30 seconds after a test), then is offered again.
    const t = setTimeout(() => setTestWait(0), Math.max(0, testWait - Date.now()));
    return () => clearTimeout(t);
  }, [testWait]);

  const listed = devices.data;
  const fromList = device && listed ? listed.find((d) => d.id === device.d.id) : undefined;
  const thisDevice = fromList && devices.dataUpdatedAt >= (device?.at ?? 0) ? fromList : device?.d;
  const gone = !!device && !!listed && storedAt > 0 && devices.dataUpdatedAt > storedAt && !fromList;

  const state = panelState({
    key: key.isPending ? "loading" : key.isError && key.data === undefined ? "error" : key.data === null ? "off" : "ready",
    support: sup,
    worker: worker.status,
    permission: perm,
    subscription: sub === undefined ? "loading" : sub === null ? "none" : "present",
    keyChanged,
    device: thisDevice,
    storeFailed,
    gone,
  });
  const { text, actions } = panelText(state, hhmm);
  const glyph = glyphOf(state);
  // This browser's own device, also while its PUT is out or after it failed (the id it stored last time).
  const ownId = getPushDevice();
  const others = listed?.filter((d) => d.id !== thisDevice?.id && d.id !== ownId);

  const settle = (focus: boolean) => {
    setBusy(undefined);
    if (focus) stateRef.current?.focus();
  };

  // The tap: subscribe is called first, straight from the click, so the browser sees the person's own gesture.
  const turnOn = () => {
    if (!reg || !keyData || busy) return;
    const p = subscribe(reg, keyData.public_key);
    setBusy("turn-on");
    setNote("");
    void (async () => {
      let s: PushSubscription;
      try {
        s = await p;
      } catch (e) {
        setPerm(permission());
        const name = e instanceof Error ? e.name : "";
        setNote(name === "NotAllowedError" && permission() === "denied" ? "" : name === "NotAllowedError" ? "The browser did not turn notifications on." : `The browser could not turn notifications on: ${why(e)}.`);
        return settle(false);
      }
      setPerm(permission());
      setSub(s);
      setKeyChanged(false);
      setFastUntil(Date.now() + 30_000);
      await applyStored(s, await store(s, keyData));
      settle(true);
    })();
  };

  const test = () => {
    if (!thisDevice || busy) return;
    setBusy("test");
    setNote("");
    sendTest(thisDevice.id).then(
      (d) => {
        setDevice({ d, at: Date.now() });
        setFastUntil(Date.now() + 30_000);
        setTestWait(Date.now() + 30_000);
        setNote("The server queued a test notification. What happened to it appears above.");
        void qc.invalidateQueries({ queryKey: devicesKey });
        settle(false);
      },
      (e: unknown) => {
        if (e instanceof ApiError && (e.status === 429 || e.status === 503)) {
          const sec = e.retryAfterSec ?? (e.status === 503 ? 5 : 30);
          setTestWait(Date.now() + sec * 1000);
          setNote(e.status === 429 ? `No test can be sent now. Try again in ${sec} seconds.` : `The server's push queue is full. Try again in ${sec} seconds.`);
        } else if (e instanceof ApiError && e.status === 404) {
          void qc.invalidateQueries({ queryKey: devicesKey });
          setNote("The server no longer holds this device.");
        } else setNote(`The test was not sent: ${why(e)}.`);
        settle(false);
      },
    );
  };

  const turnOff = () => {
    if (busy) return;
    setBusy("turn-off");
    setNote("");
    void (async () => {
      const id = thisDevice?.id ?? getPushDevice();
      try {
        if (id) await removeDevice(id).catch((e: unknown) => (e instanceof ApiError && e.status === 404 ? undefined : Promise.reject(e)));
      } catch (e) {
        setNote(`Notifications were not turned off: ${why(e)}.`);
        return settle(false);
      }
      try {
        if (sub) await unsubscribe(sub);
      } catch (e) {
        // The server forgot the device: a second tap finds it gone (404) and tries the browser again.
        void qc.invalidateQueries({ queryKey: devicesKey });
        setNote(`The server no longer sends to this device, but the browser kept its subscription: ${why(e)}.`);
        return settle(false);
      }
      setPushDevice(undefined);
      setSub(null);
      setDevice(undefined);
      setStoredAt(0);
      setStoreFailed(false);
      setKeyChanged(false);
      void qc.invalidateQueries({ queryKey: devicesKey });
      settle(true);
    })();
  };

  const remove = (d: PushDevice) => {
    if (busy) return;
    setBusy("remove");
    setNote("");
    removeDevice(d.id)
      .catch((e: unknown) => (e instanceof ApiError && e.status === 404 ? undefined : Promise.reject(e)))
      .then(
        () => setNote(`The device at ${d.host || "an unknown push service"} was removed.`),
        (e: unknown) => setNote(`The device was not removed: ${why(e)}.`),
      )
      .finally(() => {
        void qc.invalidateQueries({ queryKey: devicesKey });
        settle(false);
      });
  };

  return (
    <section className="push" aria-labelledby="push-heading">
      <h2 id="push-heading">Notifications</h2>
      <p ref={stateRef} tabIndex={-1} className="push__state" data-push-state={state.kind} aria-live="polite">
        {glyph ? <Glyph name={glyph} /> : null}
        <span>{text}</span>
      </p>
      {actions.length > 0 ? (
        <div className="push__actions">
          {actions.includes("turn-on") ? (
            <button type="button" className="btn btn--primary" disabled={!!busy} onClick={turnOn}>
              {busy === "turn-on" ? "Turning on…" : "Turn on notifications"}
            </button>
          ) : null}
          {actions.includes("test") ? (
            <button type="button" className="btn" disabled={!!busy || testWait > 0} onClick={test}>
              {busy === "test" ? "Sending…" : "Send a test"}
            </button>
          ) : null}
          {actions.includes("turn-off") ? (
            <button type="button" className="btn" disabled={!!busy} onClick={turnOff}>
              {busy === "turn-off" ? "Turning off…" : "Turn off on this device"}
            </button>
          ) : null}
        </div>
      ) : null}
      <p className="push__note" role="status">
        {note}
      </p>
      {others ? (
        <div className="push__others">
          <h3 className="push__others-head">Other devices: {others.length}</h3>
          {others.length > 0 ? (
            <ul className="plain-list push__devices">
              {others.map((d) => (
                <li key={d.id} className="push__device">
                  <span className="push__host">{d.host || "unknown push service"}</span>
                  <span className="muted">
                    added <DateTime iso={d.created_at} />
                  </span>
                  <span>{deviceWords(d, hhmm)}</span>
                  <button type="button" className="btn" disabled={!!busy} aria-label={`Remove the device at ${d.host || "an unknown push service"}, added ${d.created_at ? formatDateTime(d.created_at) : "at an unknown time"}`} onClick={() => remove(d)}>
                    Remove
                  </button>
                </li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : devices.isError ? (
        <p className="push__note">The server's list of devices could not be read: {why(devices.error)}.</p>
      ) : null}
    </section>
  );
}
