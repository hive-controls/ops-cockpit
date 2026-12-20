import { render } from "@testing-library/react";
import { App } from "../src/App";
import { createQueryClient } from "../src/api/queryClient";
import { clearExpired } from "../src/api/authGate";
import { FakeEventSource } from "./network";
import type { CreateEventSource } from "../src/live/LiveProvider";

export function renderApp(path = "/fleet") {
  window.history.pushState({}, "", path);
  clearExpired();
  FakeEventSource.reset();
  const queryClient = createQueryClient();
  const createEventSource: CreateEventSource = (url) => new FakeEventSource(url) as never;
  const view = render(<App queryClient={queryClient} createEventSource={createEventSource} />);
  return { ...view, queryClient };
}
