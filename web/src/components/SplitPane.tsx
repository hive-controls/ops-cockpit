import type { ReactNode } from "react";

/**
 * A list with an optional detail beside it (UI spec 2 responsive tiers): at
 * 1024 px and wider both are shown; narrower, an open detail takes the whole
 * page and the list is hidden until the user goes back. Both stay in the DOM
 * so the list keeps its state.
 */
export function SplitPane({ list, detail }: { list: ReactNode; detail?: ReactNode }) {
  return (
    <div className={`split${detail ? " split--detail" : ""}`}>
      <div className="split__list">{list}</div>
      {detail ? <div className="split__detail">{detail}</div> : null}
    </div>
  );
}
