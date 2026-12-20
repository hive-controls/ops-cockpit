// Memory search (UI spec section 5): find and read what the fleet decided and
// learned. One page serves /memory and /memory/:id so the search and the open
// entry share the URL (?q&repo&limit). Entries are agent-written, so every
// field of one is hostile input: it is rendered as text only.
import { useEffect, useId, useMemo, useRef, useState, type FormEvent, type KeyboardEvent } from "react";
import { Link, useLocation, useSearch } from "wouter";
import { ApiError } from "../api/http";
import { useMemoryEntry, useMemorySearch, type MemoryQuery } from "../api/memory";
import { useNodes } from "../api/nodes";
import { BodyText } from "../components/BodyText";
import { Chip, MechanismState } from "../components/Chip";
import { CopyButton } from "../components/CopyButton";
import { DataState } from "../components/DataState";
import { Fact } from "../components/Fact";
import { Glyph } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { OperatorText } from "../components/OperatorText";
import { SplitPane } from "../components/SplitPane";
import { RateLimitedState } from "../components/states";
import { TerminalCommand } from "../components/TerminalCommand";
import { ClockTime, Time } from "../components/Time";
import { MechanismAbsent, type FleetMemoryHit, type MemoryEntry } from "../generated/cockpitapi";
import { structuredJson } from "../lib/body";
import { useLiveSnapshot } from "../live/LiveProvider";
import { bodyText, clip } from "../lib/text";
import {
  DEFAULT_LIMIT,
  LIMITS,
  MAX_QUERY_CHARS,
  canSearch,
  entryLink,
  kindOf,
  machineOf,
  mayHaveMore,
  memoryEntryHref,
  memoryListHref,
  memorySearchString,
  parseMemoryParams,
  resultsLine,
  searchCommand,
  showCommand,
  snippetOf,
  titleOf,
} from "../memory/model";

const EXAMPLES = ["model tier", "review checklist"] as const;

function ModeLabel({ searchOffered }: { searchOffered: boolean }) {
  return (
    <p className="mode-label" data-testid="memory-mode">
      <span className="muted">Mode:</span> <Chip tone="neutral" glyph="search">Keyword</Chip>
      {!searchOffered ? <MechanismState state={MechanismAbsent} /> : null}
    </p>
  );
}

/** What a search is and is not, shown before the first one: no list, no claim about what the server holds. */
function BeforeSearch({ onExample }: { onExample: (q: string) => void }) {
  return (
    <div className="state" data-testid="memory-before">
      <p className="state__title">Search the fleet's memory</p>
      <p>Searches titles, summaries and bodies of entries pushed from workstations to this server. Keyword match only, not semantic.</p>
      <p>
        Try an example (it fills the box; press Search to run it):{" "}
        <span className="chips">
          {EXAMPLES.map((e) => (
            <button key={e} type="button" className="btn" onClick={() => onExample(e)}>
              {e}
            </button>
          ))}
        </span>
      </p>
      <p>The Repo filter narrows a search to one repo, by its exact name.</p>
      <TerminalCommand command={searchCommand({ q: "", repo: "", limit: DEFAULT_LIMIT })} label="The same search from a terminal" />
    </div>
  );
}

interface FormProps {
  params: MemoryQuery;
  repoSuggestions: string[];
  showHelp: boolean;
  /** True while an entry is open: a search then always goes to the results page. */
  entryOpen: boolean;
  /** The same search was run again: the address will not change, so the page must be told. */
  onRerun: () => void;
}

function SearchForm({ params, repoSuggestions, showHelp, entryOpen, onRerun }: FormProps) {
  const [, navigate] = useLocation();
  const [q, setQ] = useState(params.q);
  const [repo, setRepo] = useState(params.repo);
  const [limit, setLimit] = useState(params.limit);
  const [error, setError] = useState("");
  // The boxes follow the address when it changes (back, forward, a link, Clear); typing in between is kept.
  const committed = memorySearchString(params);
  const [seen, setSeen] = useState(committed);
  if (seen !== committed) {
    setSeen(committed);
    setQ(params.q);
    setRepo(params.repo);
    setLimit(params.limit);
    setError("");
  }
  const input = useRef<HTMLInputElement>(null);
  const ids = { q: useId(), repo: useId(), limit: useId(), err: useId(), repos: useId() };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const next: MemoryQuery = { q: q.trim(), repo: repo.trim(), limit };
    if (!canSearch(next)) {
      setError("Enter a word or phrase to search for.");
      input.current?.focus();
      return;
    }
    setError("");
    // Searching again with nothing changed runs the search again (the address would not change).
    if (!entryOpen && memorySearchString(next) === committed) onRerun();
    else navigate(memoryListHref(next));
  };

  return (
    <>
      <form role="search" aria-label="Search memory" className="memory-form" onSubmit={submit} noValidate>
        <div className="field memory-form__q">
          <label htmlFor={ids.q}>Search memory</label>
          <input
            ref={input}
            id={ids.q}
            type="search"
            name="q"
            value={q}
            maxLength={MAX_QUERY_CHARS}
            autoComplete="off"
            placeholder="search memory…"
            aria-invalid={error ? true : undefined}
            aria-describedby={error ? ids.err : undefined}
            onChange={(e) => {
              setQ(e.target.value);
              setError("");
            }}
          />
          {error ? (
            <p id={ids.err} className="field__error" role="alert">
              <Glyph name="error" /> {error}
            </p>
          ) : null}
        </div>
        <div className="field">
          <label htmlFor={ids.repo}>Repo</label>
          <input id={ids.repo} type="text" name="repo" value={repo} maxLength={256} autoComplete="off" list={ids.repos} onChange={(e) => setRepo(e.target.value)} />
          <datalist id={ids.repos}>
            {repoSuggestions.map((s) => (
              <option key={s} value={s} />
            ))}
          </datalist>
        </div>
        <div className="field">
          <label htmlFor={ids.limit}>Results</label>
          <select id={ids.limit} value={limit} onChange={(e) => setLimit(Number(e.target.value))}>
            {LIMITS.map((n) => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>
        </div>
        <div className="memory-form__actions">
          <button type="submit" className="btn btn--primary">
            Search
          </button>
          <button
            type="button"
            className="btn"
            onClick={() => {
              setQ("");
              setRepo("");
              setLimit(DEFAULT_LIMIT);
              setError("");
              navigate("/memory");
              input.current?.focus();
            }}
          >
            Clear
          </button>
        </div>
      </form>
      {showHelp ? (
        <BeforeSearch
          onExample={(e) => {
            setQ(e);
            setError("");
            input.current?.focus();
          }}
        />
      ) : null}
    </>
  );
}

function Tag({ children }: { children: string }) {
  return (
    <span className="tag">
      <OperatorText value={children} max={30} />
    </span>
  );
}

/** One hit: title, snippet and provenance as text. Rank is the order; no score is shown here. */
function Hit({ hit, params, selected, tabbable, index }: { hit: FleetMemoryHit; params: MemoryQuery; selected: boolean; tabbable: boolean; index: number }) {
  const kind = kindOf(hit);
  const machine = machineOf(hit);
  const snippet = snippetOf(hit);
  return (
    <li className={`result${selected ? " is-selected" : ""}`} data-hit-id={hit.id}>
      <Link
        href={memoryEntryHref(hit.id, params)}
        className="result__title"
        data-roving={index}
        tabIndex={tabbable ? 0 : -1}
        aria-current={selected ? "true" : undefined}
      >
        <OperatorText value={titleOf(hit)} max={120} />
      </Link>
      {snippet ? <p className="result__snippet">{snippet}</p> : null}
      <p className="result__meta">
        {hit.repo ? <OperatorText value={hit.repo} max={40} className="result__repo" /> : null}
        {hit.project && hit.project !== hit.repo ? <OperatorText value={hit.project} max={40} /> : null}
        {kind ? <Tag>{kind}</Tag> : null}
        {machine ? <OperatorText value={machine} max={40} /> : null}
        {hit.created_at ? <Time iso={hit.created_at} /> : null}
      </p>
      {hit.tags && hit.tags.length > 0 ? (
        <ul className="tags" aria-label="Tags">
          {hit.tags.map((t, i) => (
            <li key={`${i}:${t}`}>
              <Tag>{t}</Tag>
            </li>
          ))}
        </ul>
      ) : null}
      {hit.superseded_by || hit.truncated ? (
        <p className="chips">
          {hit.superseded_by ? (
            <Chip tone="stale" glyph="stale">
              Superseded
            </Chip>
          ) : null}
          {hit.truncated ? (
            <Chip tone="inert" glyph="info">
              Shortened in this list
            </Chip>
          ) : null}
          {hit.truncated ? <span className="muted">Open the entry to read the full text.</span> : null}
        </p>
      ) : null}
    </li>
  );
}

function Results({ hits, params, selectedId }: { hits: FleetMemoryHit[]; params: MemoryQuery; selectedId: string | undefined }) {
  const [, navigate] = useLocation();
  const selectedIndex = Math.max(0, hits.findIndex((h) => h.id === selectedId));
  const [active, setActive] = useState(selectedIndex);
  const list = useRef<HTMLOListElement>(null);
  const tabbable = Math.min(active, hits.length - 1);

  const move = (to: number) => {
    const links = list.current?.querySelectorAll<HTMLElement>("a[data-roving]");
    if (!links || links.length === 0) return;
    const i = Math.max(0, Math.min(links.length - 1, to));
    setActive(i);
    links[i]?.focus();
  };
  const onKeyDown = (e: KeyboardEvent<HTMLOListElement>) => {
    const i = Number((e.target as HTMLElement).dataset.roving ?? tabbable);
    if (e.key === "ArrowDown") move(i + 1);
    else if (e.key === "ArrowUp") move(i - 1);
    else if (e.key === "Home") move(0);
    else if (e.key === "End") move(hits.length - 1);
    else if (e.key === "Escape" && selectedId) navigate(memoryListHref(params));
    else return;
    e.preventDefault();
  };
  return (
    // Arrow keys move between the links (roving focus); Enter follows the focused link natively.
    // eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions
    <ol
      ref={list}
      className="results"
      aria-label="Results"
      onKeyDown={onKeyDown}
      onFocus={(e) => {
        const n = (e.target as HTMLElement).dataset.roving;
        if (n !== undefined) setActive(Number(n));
      }}
    >
      {hits.map((h, i) => (
        <Hit key={h.id} hit={h} params={params} selected={h.id === selectedId} tabbable={i === tabbable} index={i} />
      ))}
    </ol>
  );
}

/** Scores are only shown here: relative to one search, so never in the list and never as a percentage. */
function RankingDetails({ hits }: { hits: FleetMemoryHit[] }) {
  return (
    <details className="ranking">
      <summary>Ranking details</summary>
      <p className="muted" title="Scores come from keyword rank (BM25) adjusted for recency. They are relative to this search and this body of entries: they are not percentages and not comparable between searches.">
        Keyword scores for this search, best first. They are relative to this search only: not percentages, and not comparable between searches.
      </p>
      <ol className="ranking__list">
        {hits.map((h) => (
          <li key={h.id}>
            <OperatorText value={titleOf(h)} max={60} /> <span className="muted">score {h.score.toPrecision(3)}</span>
          </li>
        ))}
      </ol>
    </details>
  );
}

function NoResults({ params }: { params: MemoryQuery }) {
  const [, navigate] = useLocation();
  return (
    <div className="state state--empty" data-testid="memory-none">
      <p className="state__title">No keyword matches for “{clip(params.q, 120)}”.</p>
      {params.repo ? (
        <p className="chips">
          <span className="muted">Filters:</span>
          <button type="button" className="btn" onClick={() => navigate(memoryListHref({ ...params, repo: "" }))}>
            Repo: <OperatorText value={params.repo} max={40} /> <span aria-hidden="true">✕</span>
            <span className="visually-hidden"> — remove filter</span>
          </button>
          <button type="button" className="btn" onClick={() => navigate(memoryListHref({ ...params, repo: "" }))}>
            Clear filters
          </button>
        </p>
      ) : null}
      <p>Try fewer or different words. A query is cut into words (letters and digits); punctuation alone matches nothing.</p>
    </div>
  );
}

/** A query the server refused (400): its words are shown verbatim, and nothing is retried. */
function Refused({ error }: { error: ApiError }) {
  return (
    <div className="state state--error" role="alert" data-testid="memory-refused">
      <p className="state__title">
        <Glyph name="error" /> The server did not accept this search.
      </p>
      {error.body?.error ? <p>It said: {error.body.error}</p> : null}
      {error.body?.hint ? <p>{error.body.hint}</p> : null}
      <p className="muted">A query is plain words: at most 2048 characters and 32 distinct words. Change it and search again.</p>
    </div>
  );
}

function SearchResults({ params, selectedId, runs }: { params: MemoryQuery; selectedId: string | undefined; runs: number }) {
  const query = useMemorySearch(params, true);
  const announce = useAnnounce();
  const key = `${params.q}\u0000${params.repo}\u0000${params.limit}\u0000${runs}`;
  // One polite announcement per completed search (a new query, or the same one run again), never per refetch:
  // it waits for an answer that arrived after the search was asked for, and says nothing for later wakes or focus.
  const asked = useRef({ at: 0, announced: false });
  useEffect(() => {
    asked.current = { at: Date.now(), announced: false };
  }, [key]);
  // The same search asked for again: ask the server again.
  const seenRuns = useRef(runs);
  const { refetch } = query;
  useEffect(() => {
    if (seenRuns.current !== runs) {
      seenRuns.current = runs;
      void refetch();
    }
  }, [runs, refetch]);
  useEffect(() => {
    if (query.data === undefined || query.isFetching || asked.current.announced || query.dataUpdatedAt < asked.current.at) return;
    asked.current.announced = true;
    announce(resultsLine(query.data.length, params.q));
  }, [query.data, query.isFetching, query.dataUpdatedAt, announce, params.q]);

  const command = <TerminalCommand command={searchCommand(params)} label="The same search from a terminal" />;
  if (query.error instanceof ApiError && query.error.status === 400 && query.data === undefined) {
    return (
      <>
        <Refused error={query.error} />
        {command}
      </>
    );
  }
  if (query.error instanceof ApiError && query.error.status === 503 && query.data !== undefined) {
    // A busy server with results already on screen: they stay, marked, and the wait is said.
    return (
      <div>
        <RateLimitedState key={query.error.retryAfterSec ?? 0} title="The server is busy; these results are from the last successful search." retryAfterSec={query.error.retryAfterSec} onRetry={() => void query.refetch()} />
        <ResultsBody hits={query.data} params={params} selectedId={selectedId} asOf={query.dataUpdatedAt} />
        {command}
      </div>
    );
  }
  return (
    <>
      <DataState query={query} what="memory results" verb="search memory" isEmpty={(d) => d.length === 0} empty={<NoResults params={params} />}>
        {(hits) => <ResultsBody hits={hits} params={params} selectedId={selectedId} asOf={query.dataUpdatedAt} />}
      </DataState>
      {command}
    </>
  );
}

function ResultsBody({ hits, params, selectedId, asOf }: { hits: FleetMemoryHit[]; params: MemoryQuery; selectedId: string | undefined; asOf: number }) {
  const live = useLiveSnapshot();
  // With the live stream down the results are stamped with when they were fetched (UI spec 1.4, degraded).
  const notLive = live !== null && live.state !== "live" && live.state !== "connecting";
  return (
    <>
      <p className="summary" data-testid="memory-summary">
        {resultsLine(hits.length, params.q)}
        {notLive && asOf ? (
          <>
            {" "}
            <Chip tone="inert" glyph="paused">
              as of <ClockTime at={asOf} />
            </Chip>
          </>
        ) : null}
      </p>
      <Results hits={hits} params={params} selectedId={selectedId} />
      {mayHaveMore(hits.length, params.limit) ? <p className="muted">Showing the top {params.limit}; raise the number of results for more.</p> : null}
      <RankingDetails hits={hits} />
    </>
  );
}

// ---- the open entry --------------------------------------------------------

function Superseded({ id, params }: { id: string; params: MemoryQuery }) {
  const q = useMemoryEntry(id);
  const gone = q.error instanceof ApiError && q.error.status === 404;
  return (
    <div className="banner banner--warn" role="note" data-testid="memory-superseded">
      <p className="banner__text">
        <Glyph name="stale" />
        {gone ? (
          <span>
            Superseded by <OperatorText value={id} max={60} /> — Successor not found.
          </span>
        ) : (
          <span>
            Superseded by “
            <Link href={memoryEntryHref(id, params)}>
              <OperatorText value={q.data ? titleOf(q.data) : id} max={80} />
            </Link>
            ”
          </span>
        )}
      </p>
    </div>
  );
}

function Identifier({ label, value }: { label: string; value: string }) {
  return (
    <>
      <dt>{label}</dt>
      <dd className="identifier">
        <code>{bodyText(value)}</code> <CopyButton text={bodyText(value)} label={`Copy ${label.toLowerCase()}`} quiet />
      </dd>
    </>
  );
}

function Entry({ entry, params }: { entry: MemoryEntry; params: MemoryQuery }) {
  const heading = useRef<HTMLHeadingElement>(null);
  // Opening an entry moves focus to its title (X-14). The shell cannot: the entry is not rendered until it has loaded.
  useEffect(() => {
    const a = document.activeElement;
    if (a === document.body || a === null || a.closest(".results")) heading.current?.focus();
  }, [entry.id]);
  const title = titleOf(entry);
  const kind = kindOf(entry);
  const machine = machineOf(entry);
  const summary = (entry.summary ?? "").trim();
  const narrativeJson = useMemo(() => structuredJson(entry.narrative), [entry.narrative]);
  const sameAsTitle = !!summary && clip(summary, 400) === clip(entry.title ?? "", 400);
  return (
    <article className="entry" aria-labelledby="entry-title">
      {entry.superseded_by ? <Superseded id={entry.superseded_by} params={params} /> : null}
      <h1 ref={heading} id="entry-title" tabIndex={-1} data-route-heading className="entry__title">
        <OperatorText value={title} max={200} />
      </h1>
      <dl className="facts entry__meta">
        {kind ? (
          <Fact label="Kind">
            <Tag>{kind}</Tag>
          </Fact>
        ) : null}
        {entry.created_at ? (
          <Fact label="Created">
            <Time iso={entry.created_at} suffix="ago" />
          </Fact>
        ) : null}
        {entry.repo ? (
          <Fact label="Repo">
            <OperatorText value={entry.repo} max={60} />
          </Fact>
        ) : null}
        {entry.project ? (
          <Fact label="Project">
            <OperatorText value={entry.project} max={60} />
          </Fact>
        ) : null}
        {machine ? (
          <Fact label="Machine">
            <OperatorText value={machine} max={60} />
            {entry.machine_label && entry.machine_id ? <code className="machine__id"> {bodyText(entry.machine_id)}</code> : null}
          </Fact>
        ) : null}
        {entry.top_type ? (
          <Fact label="Type">
            <Tag>{entry.top_type}</Tag>
          </Fact>
        ) : null}
      </dl>
      {entry.tags && entry.tags.length > 0 ? (
        <ul className="tags" aria-label="Tags">
          {entry.tags.map((t, i) => (
            <li key={`${i}:${t}`}>
              <Tag>{t}</Tag>
            </li>
          ))}
        </ul>
      ) : null}
      {summary && !sameAsTitle ? (
        <section aria-labelledby="entry-summary">
          <h2 id="entry-summary">Summary</h2>
          <BodyText text={summary} label="Summary" />
        </section>
      ) : null}
      {entry.narrative?.trim() ? (
        <section aria-labelledby="entry-narrative">
          <h2 id="entry-narrative">Narrative</h2>
          {narrativeJson ? (
            <>
              <p className="muted">Structured: this narrative is JSON.</p>
              {/* A scrollable region must be keyboard focusable (WCAG 2.1.1). */}
              {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
              <pre className="code-block__pre" role="region" tabIndex={0} aria-label="Structured narrative">
                <code>{bodyText(narrativeJson)}</code>
              </pre>
            </>
          ) : (
            <BodyText text={entry.narrative} label="Narrative" />
          )}
        </section>
      ) : null}
      {entry.body?.trim() ? (
        <section aria-labelledby="entry-body">
          <h2 id="entry-body">Body</h2>
          <BodyText text={entry.body} label="Body" />
        </section>
      ) : null}
      <details className="identifiers">
        <summary>Identifiers</summary>
        <dl className="facts">
          <Identifier label="Id" value={entry.id} />
          {entry.origin_id ? <Identifier label="Origin id" value={entry.origin_id} /> : null}
          {entry.content_hash ? <Identifier label="Content hash" value={entry.content_hash} /> : null}
        </dl>
      </details>
      <div className="entry__actions">
        <CopyButton text={entryLink(entry.id, window.location.origin)} label="Copy link" />
      </div>
      <TerminalCommand command={showCommand(entry.id)} label="Read this entry from a terminal" />
    </article>
  );
}

function EntryPane({ id, params }: { id: string; params: MemoryQuery }) {
  const q = useMemoryEntry(id);
  const [, navigate] = useLocation();
  const back = (
    <p className="entry__back">
      <Link href={memoryListHref(params)}>← {canSearch(params) ? "Back to results" : "Back to Memory"}</Link>
    </p>
  );
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "Escape" && !e.defaultPrevented) {
      e.preventDefault();
      navigate(memoryListHref(params));
    }
  };
  let body;
  if (q.error instanceof ApiError && q.error.status === 404 && q.data === undefined) {
    body = (
      <section className="state" aria-labelledby="entry-missing">
        <h1 id="entry-missing" tabIndex={-1} data-route-heading>
          Memory entry
        </h1>
        <p role="status">
          <Glyph name="info" /> This entry no longer exists or you may not read it.
        </p>
      </section>
    );
  } else {
    body = (
      <DataState query={q} what="the memory entry" verb="read this entry">
        {(entry) => <Entry entry={entry} params={params} />}
      </DataState>
    );
  }
  return (
    // Esc closes the pane (back to the results); the pane is not itself interactive.
    // eslint-disable-next-line jsx-a11y/no-static-element-interactions
    <div className="entry-pane" onKeyDown={onKeyDown}>
      {back}
      {body}
    </div>
  );
}

// ---- the page --------------------------------------------------------------

export function MemoryView({ entryId, searchOffered, fleetOffered }: { entryId?: string; searchOffered: boolean; fleetOffered: boolean }) {
  const search = useSearch();
  const params = useMemo(() => parseMemoryParams(search), [search]);
  const searching = searchOffered && canSearch(params);
  const [runs, setRuns] = useState(0);
  // Repo suggestions are the repo slugs the machines reported; they are a convenience, so a failure to load them is not shown.
  const nodes = useNodes(fleetOffered && searchOffered);
  const repoSuggestions = useMemo(
    () => [...new Set((nodes.data ?? []).flatMap((n) => (n.inventory?.repos ?? []).map((r) => r.slug)))].filter(Boolean).sort(),
    [nodes.data],
  );

  const list = (
    <>
      {entryId ? null : (
        <h1 tabIndex={-1} data-route-heading className="view__title">
          Memory
        </h1>
      )}
      {searchOffered ? (
        <SearchForm params={params} repoSuggestions={repoSuggestions} showHelp={!searching && !entryId} entryOpen={!!entryId} onRerun={() => setRuns((n) => n + 1)} />
      ) : (
        <div className="state" data-testid="memory-absent">
          <p className="state__title">
            <MechanismState state={MechanismAbsent} /> Keyword search is absent on this server.
          </p>
          <p>
            This server serves memory entries but does not advertise <code>memory.search.fts</code>, so there is nothing to search with. An entry can still be opened from its address.
          </p>
        </div>
      )}
      {searching ? <SearchResults params={params} selectedId={entryId} runs={runs} /> : null}
    </>
  );

  return (
    <section className="view" aria-label="Memory">
      <div className="view__head">
        {entryId ? <p className="view__crumb">Memory</p> : null}
        <ModeLabel searchOffered={searchOffered} />
      </div>
      <SplitPane list={list} detail={entryId ? <EntryPane id={entryId} params={params} /> : undefined} />
    </section>
  );
}
