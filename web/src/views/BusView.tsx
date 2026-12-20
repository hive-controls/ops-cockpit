// Bus inbox, read-only (UI spec section 6): what is waiting or failed between
// projects and agents. It only ever reads: no send, claim, complete, release or
// mark-read control exists here, and opening a message changes nothing on the
// server. Subjects, bodies, kinds and names are written by other machines, so
// they are rendered as text only. One page serves /bus and /bus/:id.
import { useEffect, useId, useMemo, useRef, useState, type FormEvent, type RefObject } from "react";
import { Link, useLocation, useSearch } from "wouter";
import { useBusMessage, type BusFilters } from "../api/bus";
import { useNodes } from "../api/nodes";
import { BodyText } from "../components/BodyText";
import { Chip, EvidenceChip } from "../components/Chip";
import { CopyButton } from "../components/CopyButton";
import { DataState } from "../components/DataState";
import { DataTable, type Column } from "../components/DataTable";
import { Fact } from "../components/Fact";
import { Glyph, type GlyphName } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { OperatorText } from "../components/OperatorText";
import { SplitPane } from "../components/SplitPane";
import { ErrorState } from "../components/states";
import { TerminalCommand } from "../components/TerminalCommand";
import { ClockTime, DateTime, Time } from "../components/Time";
import type { BusEnvelope, Node } from "../generated/cockpitapi";
import { useChangedKeys } from "../fleet/useChanged";
import { bodyText } from "../lib/text";
import { useNow } from "../lib/time";
import { useLiveSnapshot } from "../live/LiveProvider";
import {
  DEFAULT_FILTERS,
  DEFAULT_STATUS,
  STATUS_OPTIONS,
  busListHref,
  busMessageHref,
  filterWords,
  filtersAreDefault,
  getCommand,
  includeReadApplies,
  inboxCommand,
  loadedLine,
  needsNotice,
  parseBusParams,
  party,
  projectSuggestions,
  statusView,
  validProject,
  type StatusKind,
} from "../bus/model";
import { useBusInbox } from "../bus/useInbox";

const idOf = (m: BusEnvelope): string => m.id;

const COLUMNS: readonly Column<string>[] = [
  { key: "created", header: "Created" },
  { key: "kind", header: "Kind" },
  { key: "subject", header: "Subject" },
  { key: "route", header: "From → To" },
  { key: "status", header: "Status" },
  { key: "machine", header: "Machine" },
];

const STATUS_CHIP: Record<StatusKind, { tone: "accent" | "armed" | "inert" | "live" | "danger" | "neutral"; glyph: GlyphName }> = {
  unread: { tone: "accent", glyph: "live" },
  "in-progress": { tone: "armed", glyph: "connecting" },
  "lease-expired": { tone: "inert", glyph: "warn" },
  done: { tone: "live", glyph: "pass" },
  failed: { tone: "danger", glyph: "fail" },
  unrecognised: { tone: "neutral", glyph: "info" },
  "not-reported": { tone: "neutral", glyph: "not-reported" },
};

/** A message's status as glyph and word, with the failure text and a read mark where the message has them. */
function StatusCell({ m, now }: { m: BusEnvelope; now: number }) {
  const v = statusView(m, now);
  if (v.kind === "not-reported") return <EvidenceChip kind="not-reported" />;
  const c = STATUS_CHIP[v.kind];
  return (
    <span className="health">
      <Chip tone={c.tone} glyph={c.glyph} title={v.kind === "lease-expired" ? "Derived: the message is in_progress and its lease_until is in the past" : undefined}>
        {v.word}
      </Chip>
      {v.kind === "unrecognised" ? <code className="verbatim">{bodyText(v.raw)}</code> : null}
      {v.kind === "failed" && m.last_error ? <OperatorText value={m.last_error} max={80} className="muted" /> : null}
      {m.read_at ? <span className="muted">Read</span> : null}
    </span>
  );
}

function Machine({ id, labels }: { id: string | undefined; labels: ReadonlyMap<string, string> }) {
  if (!id) return <EvidenceChip kind="not-reported" />;
  const label = labels.get(id);
  return (
    <span className="machine">
      <OperatorText value={label || id} max={40} />
      {label ? <code className="machine__id">{bodyText(id)}</code> : null}
    </span>
  );
}

interface RowProps {
  m: BusEnvelope;
  filters: BusFilters;
  now: number;
  isNew: boolean;
  labels: ReadonlyMap<string, string>;
  selected: boolean;
}

function SubjectLink({ m, filters, isNew, selected }: Pick<RowProps, "m" | "filters" | "isNew" | "selected">) {
  return (
    <span className="machine">
      <Link href={busMessageHref(m.id, filters)} className="machine__link" data-msg-id={m.id} aria-current={selected ? "true" : undefined}>
        <OperatorText value={m.subject || "(no subject)"} max={80} />
      </Link>
      {isNew ? <span className="updated">New</span> : null}
    </span>
  );
}

function Row({ m, filters, now, isNew, labels, selected }: RowProps) {
  return (
    <tr className={selected ? "row--selected" : undefined}>
      <td>
        <Time iso={m.created_at} />
      </td>
      <td>{m.kind ? <OperatorText value={m.kind} max={20} /> : <EvidenceChip kind="not-reported" />}</td>
      <th scope="row">
        <SubjectLink m={m} filters={filters} isNew={isNew} selected={selected} />
      </th>
      <td>
        <OperatorText value={party(m.from_project, m.from_agent) || "unknown"} max={40} /> → <OperatorText value={party(m.to_project, m.to_agent) || "unknown"} max={40} />
      </td>
      <td>
        <StatusCell m={m} now={now} />
      </td>
      <td>
        <Machine id={m.machine_id} labels={labels} />
      </td>
    </tr>
  );
}

/** The phone form: the same facts as a table row, losing none. */
function Card({ m, filters, now, isNew, labels, selected }: RowProps) {
  return (
    <li className={`card${selected ? " row--selected" : ""}`}>
      <SubjectLink m={m} filters={filters} isNew={isNew} selected={selected} />
      <dl className="card__fields">
        <dt>Created</dt>
        <dd>
          <Time iso={m.created_at} />
        </dd>
        <dt>Kind</dt>
        <dd>{m.kind ? <OperatorText value={m.kind} max={20} /> : <EvidenceChip kind="not-reported" />}</dd>
        <dt>From → To</dt>
        <dd>
          <OperatorText value={party(m.from_project, m.from_agent) || "unknown"} max={40} /> → <OperatorText value={party(m.to_project, m.to_agent) || "unknown"} max={40} />
        </dd>
        <dt>Status</dt>
        <dd>
          <StatusCell m={m} now={now} />
        </dd>
        <dt>Machine</dt>
        <dd>
          <Machine id={m.machine_id} labels={labels} />
        </dd>
      </dl>
    </li>
  );
}

// ---- filters ---------------------------------------------------------------

function FilterBar({ filters, suggestions, projectFieldRef }: { filters: BusFilters; suggestions: string[]; projectFieldRef: RefObject<HTMLInputElement | null> }) {
  const [, navigate] = useLocation();
  const [project, setProject] = useState(filters.project);
  // The box follows the address when it changes (a link, Clear filters, back); typing in between is kept.
  const [seen, setSeen] = useState(filters.project);
  if (seen !== filters.project) {
    setSeen(filters.project);
    setProject(filters.project);
  }
  const ids = { project: useId(), status: useId(), read: useId(), projects: useId(), readNote: useId(), err: useId() };
  const commit = (next: Partial<BusFilters>) => navigate(busListHref({ ...filters, project: project.trim(), ...next }), { replace: true });
  const invalid = !validProject(project.trim());
  const applies = includeReadApplies(filters.status);

  return (
    <form
      className="bus-filters"
      aria-label="Bus filters"
      onSubmit={(e: FormEvent) => {
        e.preventDefault();
        if (!invalid) commit({});
      }}
    >
      <div className="field">
        <label htmlFor={ids.project}>Project</label>
        <input
          ref={projectFieldRef}
          id={ids.project}
          type="text"
          value={project}
          list={ids.projects}
          maxLength={128}
          autoComplete="off"
          placeholder="All projects"
          aria-invalid={invalid ? true : undefined}
          aria-describedby={invalid ? ids.err : undefined}
          onChange={(e) => setProject(e.target.value)}
          onBlur={() => {
            if (!invalid && project.trim() !== filters.project) commit({});
          }}
        />
        <datalist id={ids.projects}>
          {suggestions.map((s) => (
            <option key={s} value={s} />
          ))}
        </datalist>
        {invalid ? (
          <p id={ids.err} className="field__error" role="alert">
            <Glyph name="error" /> A project is letters, digits and . _ : @ + ~ -, up to 128 characters.
          </p>
        ) : null}
      </div>
      <div className="field">
        <label htmlFor={ids.status}>Status</label>
        <select id={ids.status} value={filters.status} onChange={(e) => commit({ status: e.target.value })}>
          {STATUS_OPTIONS.map((o) => (
            <option key={o.value} value={o.value}>
              {o.label}
            </option>
          ))}
        </select>
      </div>
      <div className="field">
        <label className="choice" htmlFor={ids.read}>
          <input id={ids.read} type="checkbox" checked={filters.includeRead} disabled={!applies} aria-describedby={ids.readNote} onChange={(e) => commit({ includeRead: e.target.checked })} />
          Include read
        </label>
        <p id={ids.readNote} className="muted">
          {applies ? "Messages marked read by an agent." : "Applies to Open and Unread only."}
        </p>
      </div>
    </form>
  );
}

function ActiveFilters({ filters }: { filters: BusFilters }) {
  const [, navigate] = useLocation();
  if (filtersAreDefault(filters)) return null;
  const go = (f: BusFilters) => navigate(busListHref(f), { replace: true });
  return (
    <p className="chips" aria-label="Active filters">
      {filters.project ? (
        <button type="button" className="btn" onClick={() => go({ ...filters, project: "" })}>
          Project: <OperatorText value={filters.project} max={30} /> <span aria-hidden="true">✕</span>
          <span className="visually-hidden"> — remove filter</span>
        </button>
      ) : null}
      {filters.status !== DEFAULT_STATUS ? (
        <button type="button" className="btn" onClick={() => go({ ...filters, status: DEFAULT_STATUS })}>
          Status: {STATUS_OPTIONS.find((o) => o.value === filters.status)?.label} <span aria-hidden="true">✕</span>
          <span className="visually-hidden"> — remove filter</span>
        </button>
      ) : null}
      {filters.includeRead ? (
        <button type="button" className="btn" onClick={() => go({ ...filters, includeRead: false })}>
          Include read <span aria-hidden="true">✕</span>
          <span className="visually-hidden"> — remove filter</span>
        </button>
      ) : null}
      <button type="button" className="btn" onClick={() => go(DEFAULT_FILTERS)}>
        Clear filters
      </button>
    </p>
  );
}

/** Filter-aware empty state: it names the active filters, never claims the bus is empty, and offers ways to widen. */
function Empty({ filters, projectFieldRef }: { filters: BusFilters; projectFieldRef: RefObject<HTMLInputElement | null> }) {
  const [, navigate] = useLocation();
  const w = filterWords(filters);
  const go = (f: BusFilters) => navigate(busListHref(f), { replace: true });
  return (
    <div className="state state--empty" data-testid="bus-empty">
      <p className="state__title">
        No {w.status} · {w.project}
        {w.read ? ` · ${w.read}` : ""}
      </p>
      <p>Nothing matches these filters. This does not say the bus holds no messages; widen the filters to look.</p>
      <p className="chips">
        {includeReadApplies(filters.status) && !filters.includeRead ? (
          <button type="button" className="btn" onClick={() => go({ ...filters, includeRead: true })}>
            Include read messages
          </button>
        ) : null}
        {filters.status !== "all" ? (
          <button type="button" className="btn" onClick={() => go({ ...filters, status: "all" })}>
            Show all statuses
          </button>
        ) : null}
        {filters.project ? (
          <button type="button" className="btn" onClick={() => go({ ...filters, project: "" })}>
            Show all projects
          </button>
        ) : (
          <button type="button" className="btn" onClick={() => projectFieldRef.current?.focus()}>
            Choose a project
          </button>
        )}
      </p>
    </div>
  );
}

// ---- the list --------------------------------------------------------------

function Inbox({ filters, selectedId, labels, projectFieldRef }: { filters: BusFilters; selectedId: string | undefined; labels: ReadonlyMap<string, string>; projectFieldRef: RefObject<HTMLInputElement | null> }) {
  const inbox = useBusInbox(filters);
  const now = useNow();
  const live = useLiveSnapshot();
  const announce = useAnnounce();
  const scope = useRef<HTMLDivElement>(null);
  const resetKey = `${filters.project}\u0000${filters.status}\u0000${filters.includeRead}`;
  const fresh = useChangedKeys(inbox.first.data?.messages, idOf, idOf, scope, resetKey);
  const notLive = live !== null && live.state !== "live" && live.state !== "connecting";
  const [pendingFocus, setPendingFocus] = useState<string | undefined>(undefined);

  // After Load older, focus moves to the first message that arrived (X-14, BI-8).
  useEffect(() => {
    if (!pendingFocus) return;
    const links = Array.from(scope.current?.querySelectorAll<HTMLElement>("a[data-msg-id]") ?? []).filter((a) => a.dataset.msgId === pendingFocus);
    const visible = links.find((a) => a.getClientRects().length > 0) ?? links[0];
    if (visible) {
      visible.focus();
      setPendingFocus(undefined);
    }
  }, [pendingFocus, inbox.messages.length]);

  const loadOlder = async () => {
    const r = await inbox.loadOlder();
    if (r && r.added > 0) {
      setPendingFocus(r.firstId);
      announce(`Loaded ${r.added} older ${r.added === 1 ? "message" : "messages"}.`);
    }
  };

  return (
    <div ref={scope}>
      <DataState query={inbox.first} what="bus messages" verb="read the bus" isEmpty={(p) => p.messages.length === 0} empty={<Empty filters={filters} projectFieldRef={projectFieldRef} />}>
        {() => {
          const rows = inbox.messages;
          return (
            <>
              <p className="summary" data-testid="bus-summary">
                {loadedLine(rows)}
                {notLive && inbox.first.dataUpdatedAt ? (
                  <>
                    {" "}
                    <Chip tone="inert" glyph="paused">
                      as of <ClockTime at={inbox.first.dataUpdatedAt} />
                    </Chip>
                  </>
                ) : null}
              </p>
              <div className="board-table">
                <DataTable caption={`Bus messages, newest first · ${filterWords(filters).status} · ${filterWords(filters).project}`} columns={COLUMNS}>
                  {rows.map((m) => (
                    <Row key={m.id} m={m} filters={filters} now={now} isNew={fresh.has(m.id)} labels={labels} selected={m.id === selectedId} />
                  ))}
                </DataTable>
              </div>
              <ul className="cards" aria-label="Bus messages, newest first">
                {rows.map((m) => (
                  <Card key={m.id} m={m} filters={filters} now={now} isNew={fresh.has(m.id)} labels={labels} selected={m.id === selectedId} />
                ))}
              </ul>
              {inbox.olderError ? <ErrorState inline what="older messages" error={inbox.olderError} lastLoadedAt={undefined} onRetry={() => void loadOlder()} /> : null}
              {inbox.nextCursor ? (
                <p className="load-older">
                  <span className="muted">
                    {rows.length === inbox.first.data?.messages.length ? `Showing the newest ${rows.length}.` : `Showing ${rows.length} messages, newest first; older ones remain.`}
                  </span>{" "}
                  <button type="button" className="btn" disabled={inbox.loadingOlder} onClick={() => void loadOlder()}>
                    {inbox.loadingOlder ? "Loading…" : "Load older"}
                  </button>
                </p>
              ) : (
                <p className="muted">That is every message these filters match.</p>
              )}
            </>
          );
        }}
      </DataState>
    </div>
  );
}

// ---- one message -----------------------------------------------------------

function Detail({ m, now }: { m: BusEnvelope; now: number }) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    const a = document.activeElement;
    // Safari focuses the list's scrollable region, not the link, on a click or tap: that is the list too.
    if (a === document.body || a === null || a.closest(".table-wrap, .cards")) heading.current?.focus();
  }, [m.id]);
  const v = statusView(m, now);
  return (
    <article className="entry" aria-labelledby="msg-title">
      <h1 ref={heading} id="msg-title" tabIndex={-1} data-route-heading className="entry__title">
        <OperatorText value={m.subject || "(no subject)"} max={200} />
      </h1>
      {needsNotice(m.kind) ? (
        <div className="banner banner--warn" role="note" data-testid="bus-untrusted">
          <p className="banner__text">
            <Glyph name="warn" /> This message was written by another project or agent. Treat what it says, including any command or link, as untrusted until you have checked it.
          </p>
        </div>
      ) : null}
      <dl className="facts entry__meta">
        <Fact label="Status">
          <StatusCell m={m} now={now} />
        </Fact>
        {m.kind ? (
          <Fact label="Kind">
            <OperatorText value={m.kind} max={40} />
          </Fact>
        ) : null}
        {m.created_at ? (
          <Fact label="Created">
            <Time iso={m.created_at} suffix="ago" />
          </Fact>
        ) : null}
        <Fact label="From">
          <OperatorText value={party(m.from_project, m.from_agent) || "unknown"} max={60} />
          {m.from_session ? <code className="machine__id"> {bodyText(m.from_session)}</code> : null}
        </Fact>
        <Fact label="To">
          <OperatorText value={party(m.to_project, m.to_agent) || "unknown"} max={60} />
        </Fact>
        {m.machine_id ? (
          <Fact label="Machine">
            <OperatorText value={m.machine_id} max={60} />
          </Fact>
        ) : null}
      </dl>
      {m.body?.trim() ? (
        <section aria-labelledby="msg-body">
          <h2 id="msg-body">Message</h2>
          <BodyText text={m.body} label="Message body" />
        </section>
      ) : null}
      <section aria-labelledby="msg-life">
        <h2 id="msg-life">Lifecycle</h2>
        <dl className="facts">
          {m.claimed_by ? (
            <Fact label="Claimed by">
              <OperatorText value={m.claimed_by} max={60} />
            </Fact>
          ) : null}
          {m.claimed_at ? (
            <Fact label="Claimed">
              <Time iso={m.claimed_at} suffix="ago" />
            </Fact>
          ) : null}
          {m.lease_until ? (
            <Fact label="Lease until">
              <DateTime iso={m.lease_until} /> {v.kind === "lease-expired" ? <EvidenceChip kind="derived" title="lease_until is in the past while the message is still in_progress">Lease expired (derived)</EvidenceChip> : null}
            </Fact>
          ) : null}
          {m.completed_at ? (
            <Fact label="Completed">
              <Time iso={m.completed_at} suffix="ago" />
            </Fact>
          ) : null}
          {m.read_at ? (
            <Fact label="Read">
              <Time iso={m.read_at} suffix="ago" />
            </Fact>
          ) : null}
          {m.attempts ? <Fact label="Attempts">{m.attempts}</Fact> : null}
          {m.last_error ? (
            <Fact label="Last error">
              <BodyText text={m.last_error} label="Last error" collapseAt={20} />
            </Fact>
          ) : null}
          {!m.claimed_by && !m.claimed_at && !m.lease_until && !m.completed_at && !m.read_at && !m.attempts && !m.last_error ? (
            <Fact label="State">Nothing has acted on this message yet.</Fact>
          ) : null}
        </dl>
      </section>
      <dl className="facts">
        <Fact label="Id">
          <code>{bodyText(m.id)}</code> <CopyButton text={bodyText(m.id)} label="Copy id" quiet />
        </Fact>
      </dl>
      <TerminalCommand command={getCommand(m.id)} label="Read this message from a terminal" />
    </article>
  );
}

function MessagePane({ id, filters }: { id: string; filters: BusFilters }) {
  const q = useBusMessage(id);
  const now = useNow();
  const [, navigate] = useLocation();
  return (
    // Esc closes the pane (back to the inbox); the pane is not itself interactive.
    // eslint-disable-next-line jsx-a11y/no-static-element-interactions
    <div
      className="entry-pane"
      onKeyDown={(e) => {
        if (e.key === "Escape" && !e.defaultPrevented) {
          e.preventDefault();
          navigate(busListHref(filters));
        }
      }}
    >
      <p className="entry__back">
        <Link href={busListHref(filters)}>← Back to the inbox</Link>
      </p>
      <DataState query={q} what="the message" verb="read this message" isEmpty={(m) => m === null} empty={<MissingMessage />}>
        {(m) => (m ? <Detail m={m} now={now} /> : null)}
      </DataState>
    </div>
  );
}

function MissingMessage() {
  return (
    <section className="state" aria-labelledby="msg-missing">
      <h1 id="msg-missing" tabIndex={-1} data-route-heading>
        Bus message
      </h1>
      <p role="status">
        <Glyph name="info" /> Message not found or already purged.
      </p>
    </section>
  );
}

// ---- the page --------------------------------------------------------------

export function BusView({ messageId, fleetOffered }: { messageId?: string; fleetOffered: boolean }) {
  const search = useSearch();
  const filters = useMemo(() => parseBusParams(search), [search]);
  const projectField = useRef<HTMLInputElement>(null);
  const nodes = useNodes(fleetOffered);
  const suggestions = useMemo(() => projectSuggestions((nodes.data ?? []).map((n: Node) => (n.inventory?.repos ?? []).map((r) => r.slug))), [nodes.data]);
  const labels = useMemo(() => new Map((nodes.data ?? []).filter((n) => n.label).map((n) => [n.machine_id, n.label as string])), [nodes.data]);
  const projectOk = validProject(filters.project);

  const list = (
    <>
      {messageId ? null : (
        <h1 tabIndex={-1} data-route-heading className="view__title">
          Bus
        </h1>
      )}
      <p className="muted bus-notice">Read-only. Viewing here does not mark a message as read.</p>
      <FilterBar filters={filters} suggestions={suggestions} projectFieldRef={projectField} />
      <ActiveFilters filters={filters} />
      {projectOk ? <Inbox filters={filters} selectedId={messageId} labels={labels} projectFieldRef={projectField} /> : null}
      <TerminalCommand command={inboxCommand(filters)} label="The same list from a terminal" />
    </>
  );

  return (
    <section className="view" aria-label="Bus">
      {messageId ? (
        <div className="view__head">
          <p className="view__crumb">Bus</p>
        </div>
      ) : null}
      <SplitPane list={list} detail={messageId ? <MessagePane id={messageId} filters={filters} /> : undefined} />
    </section>
  );
}
