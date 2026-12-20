import type { ReactNode } from "react";

export interface Column<K extends string> {
  key: K;
  header: string;
  /** Present when the column can be sorted. */
  sortable?: boolean;
}

/** A captioned data table with sortable headers announced through aria-sort. */
export function DataTable<K extends string>({
  caption,
  columns,
  sortKey,
  sortDir,
  onSort,
  children,
  className,
}: {
  caption: string;
  columns: readonly Column<K>[];
  sortKey?: K;
  sortDir?: "asc" | "desc";
  onSort?: (key: K) => void;
  children: ReactNode;
  className?: string;
}) {
  return (
    // A horizontally scrollable region must be keyboard focusable (WCAG 2.1.1).
    // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
    <div className="table-wrap" role="region" aria-label={caption} tabIndex={0}>
      <table className={`data-table${className ? " " + className : ""}`}>
        <caption>{caption}</caption>
        <thead>
          <tr>
            {columns.map((c) => {
              const sorted = c.sortable && sortKey === c.key;
              return (
                <th key={c.key} scope="col" aria-sort={c.sortable ? (sorted ? (sortDir === "asc" ? "ascending" : "descending") : "none") : undefined}>
                  {c.sortable && onSort ? (
                    <button type="button" className="th-button" onClick={() => onSort(c.key)}>
                      {c.header}
                      <span aria-hidden="true" className="th-button__arrow">
                        {sorted ? (sortDir === "asc" ? "▲" : "▼") : ""}
                      </span>
                    </button>
                  ) : (
                    c.header
                  )}
                </th>
              );
            })}
          </tr>
        </thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  );
}
