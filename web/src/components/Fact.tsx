import type { ReactNode } from "react";

/** One labelled fact in a `<dl className="facts">`: used by the Memory entry and the Bus message. */
export function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt>{label}</dt>
      <dd>{children}</dd>
    </>
  );
}
