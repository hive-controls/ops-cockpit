import { useAnnounce } from "./LiveRegion";
import { Glyph } from "./Icon";

/** Copies text to the clipboard and announces the outcome politely (never silently, never on failure only); true if copied. */
export function useCopy(what = "text"): (text: string) => Promise<boolean> {
  const announce = useAnnounce();
  return async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      announce("Copied");
      return true;
    } catch {
      announce(`Copy failed: select the ${what} and copy it by hand`);
      return false;
    }
  };
}

/** An icon-and-word copy control; `label` names what is copied for assistive technology ("Copy link", "Copy id"). */
export function CopyButton({ text, label, quiet = false }: { text: string; label: string; quiet?: boolean }) {
  const copy = useCopy();
  return (
    <button type="button" className={`btn btn--icon${quiet ? " btn--quiet" : ""}`} onClick={() => void copy(text)} aria-label={label}>
      <Glyph name="copy" />
      <span className="btn__text">{label.startsWith("Copy ") ? "Copy" : label}</span>
    </button>
  );
}
