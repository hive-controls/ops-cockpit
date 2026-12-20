import js from "@eslint/js";
import globals from "globals";
import tseslint from "typescript-eslint";
import reactHooks from "eslint-plugin-react-hooks";
import jsxA11y from "eslint-plugin-jsx-a11y";

export default tseslint.config(
  { ignores: ["node_modules", "test-results", "playwright-report", "../internal/web/dist"] },
  js.configs.recommended,
  ...tseslint.configs.recommended,
  jsxA11y.flatConfigs.recommended,
  {
    files: ["**/*.{ts,tsx}"],
    languageOptions: { globals: { ...globals.browser } },
    plugins: { "react-hooks": reactHooks },
    rules: {
      ...reactHooks.configs.recommended.rules,
      // The CSP forbids inline style attributes; a style prop is how one would
      // be written, so it is a lint error here.
      "no-restricted-syntax": [
        "error",
        { selector: "JSXAttribute[name.name='style']", message: "No style props: the CSP forbids inline styles. Use a class." },
        { selector: "JSXAttribute[name.name='dangerouslySetInnerHTML']", message: "Untrusted text is rendered inert; never inject HTML." },
      ],
      "no-restricted-globals": ["error", { name: "localStorage", message: "Use src/lib/prefs.ts; nothing secret is ever stored." }],
    },
  },
  {
    files: ["public/**/*.js"],
    languageOptions: { globals: { ...globals.browser } },
  },
  {
    files: ["scripts/**/*.mjs", "*.config.{js,ts}", "e2e/**/*.{ts,mjs}"],
    languageOptions: { globals: { ...globals.node } },
  },
  {
    // The one module that may touch storage, and only for non-secret preferences.
    files: ["src/lib/prefs.ts"],
    rules: { "no-restricted-globals": "off" },
  },
);
