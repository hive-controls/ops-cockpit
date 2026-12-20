import { Link } from "wouter";

export function NotFound() {
  return (
    <section>
      <h1 tabIndex={-1} data-route-heading>
        Page not found
      </h1>
      <p>This address is not part of the app.</p>
      <p>
        <Link href="/">Go to the start page</Link>
      </p>
    </section>
  );
}
