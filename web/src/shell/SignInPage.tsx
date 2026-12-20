import { IconSprite } from "../components/Icon";
import { ModeBadge } from "./ModeBadge";
import { SignInForm } from "./SignIn";

/** The not-signed-in page: mode badge from the short /v1/meta, no capability list (SH-10). */
export function SignInPage({ mode }: { mode: string | undefined }) {
  return (
    <div className="signin-page">
      <IconSprite />
      <main id="main" className="signin-page__panel">
        <p className="brand">Cockpit</p>
        <ModeBadge mode={mode} />
        <h1 tabIndex={-1} data-route-heading>
          Sign in
        </h1>
        <SignInForm />
      </main>
    </div>
  );
}
