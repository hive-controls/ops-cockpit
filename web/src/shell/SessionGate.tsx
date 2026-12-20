import { Dialog } from "../components/Dialog";
import { useSessionExpired } from "../api/authGate";
import { SignInForm } from "./SignIn";

/**
 * Re-authenticates in place after a 401 (UI spec 1.4): a modal over the view,
 * so the route and any in-memory drafts stay as they are. It closes only by
 * signing in.
 */
export function SessionGate() {
  const expired = useSessionExpired();
  if (!expired) return null;
  return (
    <Dialog title="Your session ended" onClose={() => {}} dismissable={false}>
      <p>Sign in again to continue. Your place and anything you typed are kept.</p>
      <SignInForm inPlace />
    </Dialog>
  );
}
