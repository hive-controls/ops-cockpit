import { useId, useMemo, useState } from "react";
import { useLocation } from "wouter";
import { useQueryClient } from "@tanstack/react-query";
import { Dialog } from "../components/Dialog";
import { OperatorText } from "../components/OperatorText";
import { nodesKey } from "../api/nodes";
import type { Node } from "../generated/cockpitapi";
import { machineName } from "../fleet/model";
import { stripFormatChars } from "../lib/text";

interface Result {
  id: string;
  label: string;
  hint: string;
  path: string;
  node?: Node;
}

/**
 * The palette (UI spec section 3): jump to a machine by name from the list
 * already loaded. Searching memory belongs to the Memory view; when the server
 * offers memory the palette only offers to open that view with the query
 * (Shift+Enter does the same). It navigates; it never runs an action.
 */
export function GlobalSearch({ onClose, memoryOffered }: { onClose: () => void; memoryOffered: boolean }) {
  const qc = useQueryClient();
  const [, navigate] = useLocation();
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const listId = useId();

  const results = useMemo<Result[]>(() => {
    const nodes = qc.getQueryData<Node[]>(nodesKey) ?? [];
    const needle = q.trim().toLowerCase();
    const out: Result[] = [];
    if (needle) {
      for (const n of nodes) {
        const name = stripFormatChars(machineName(n));
        if (name.toLowerCase().includes(needle) || n.machine_id.toLowerCase().includes(needle)) {
          out.push({ id: `m-${n.machine_id}`, label: name, hint: n.machine_id, path: `/fleet/machines/${encodeURIComponent(n.machine_id)}`, node: n });
        }
        if (out.length >= 8) break;
      }
      if (memoryOffered) {
        out.push({ id: "memory", label: `Open Memory with “${stripFormatChars(q.trim())}”`, hint: "Memory", path: `/memory?q=${encodeURIComponent(q.trim())}` });
      }
    }
    return out;
  }, [q, qc, memoryOffered]);

  const go = (r: Result | undefined) => {
    if (!r) return;
    onClose();
    navigate(r.path);
  };

  return (
    <Dialog title="Search" onClose={onClose} className="dialog--palette">
      <label htmlFor="palette-input" className="visually-hidden">
        Search machines
      </label>
      <input
        id="palette-input"
        type="search"
        role="combobox"
        aria-expanded={results.length > 0}
        aria-controls={listId}
        aria-activedescendant={results[active] ? `opt-${results[active].id}` : undefined}
        aria-autocomplete="list"
        placeholder="Jump to a machine…"
        value={q}
        onChange={(e) => {
          setQ(e.target.value);
          setActive(0);
        }}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown") {
            e.preventDefault();
            setActive((i) => Math.min(results.length - 1, i + 1));
          } else if (e.key === "ArrowUp") {
            e.preventDefault();
            setActive((i) => Math.max(0, i - 1));
          } else if (e.key === "Enter") {
            e.preventDefault();
            if (e.shiftKey && memoryOffered) {
              onClose();
              navigate(`/memory?q=${encodeURIComponent(q.trim())}`);
            } else go(results[active]);
          }
        }}
      />
      <ul id={listId} role="listbox" aria-label="Results" className="palette__list">
        {results.map((r, i) => (
          // Options are driven from the input by the keyboard (aria-activedescendant); click is the pointer path.
          // eslint-disable-next-line jsx-a11y/click-events-have-key-events
          <li key={r.id} id={`opt-${r.id}`} role="option" aria-selected={i === active} className={i === active ? "is-active" : undefined} onMouseDown={(e) => e.preventDefault()} onClick={() => go(r)}>
            <OperatorText value={r.label} /> <span className="muted">{r.hint}</span>
          </li>
        ))}
      </ul>
      {q.trim() && results.length === 0 ? <p className="muted">No loaded machine matches “{stripFormatChars(q.trim())}”.</p> : null}
      {!q.trim() ? <p className="muted">Type a machine name or id. Only machines already loaded are searched.</p> : null}
    </Dialog>
  );
}
