import { Dialog } from "../components/Dialog";
import { setSingleKeyShortcuts, setTheme, useSingleKeyShortcuts, useTheme, type ThemeChoice } from "../lib/prefs";
import { shortcuts } from "../shortcuts/registry";

const THEMES: { value: ThemeChoice; label: string }[] = [
  { value: "system", label: "Follow the system" },
  { value: "light", label: "Light" },
  { value: "dark", label: "Dark" },
];

export function Preferences({ onClose }: { onClose: () => void }) {
  const theme = useTheme();
  const single = useSingleKeyShortcuts();
  return (
    <Dialog title="Preferences" onClose={onClose}>
      <fieldset className="fieldset">
        <legend>Theme</legend>
        {THEMES.map((t) => (
          <label key={t.value} className="choice">
            <input type="radio" name="theme" value={t.value} checked={theme === t.value} onChange={() => setTheme(t.value)} /> {t.label}
          </label>
        ))}
      </fieldset>
      <label className="choice">
        <input type="checkbox" checked={single} onChange={(e) => setSingleKeyShortcuts(e.target.checked)} /> Single-key shortcuts (such as “/” and “?”)
      </label>
    </Dialog>
  );
}

export function ShortcutHelp({ onClose }: { onClose: () => void }) {
  const single = useSingleKeyShortcuts();
  return (
    <Dialog title="Keyboard shortcuts" onClose={onClose}>
      <table className="plain">
        <caption className="visually-hidden">Keyboard shortcuts</caption>
        <thead>
          <tr>
            <th scope="col">Keys</th>
            <th scope="col">Does</th>
          </tr>
        </thead>
        <tbody>
          {shortcuts().map((s) => (
            <tr key={s.key}>
              <td>
                <kbd>{s.key.replace("mod+", "Ctrl/Cmd+")}</kbd>
              </td>
              <td>
                {s.description}
                {s.singleKey && !single ? " (turned off in Preferences)" : ""}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </Dialog>
  );
}
