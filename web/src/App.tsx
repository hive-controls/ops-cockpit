import { lazy, Suspense, useEffect, useState } from "react";
import { Redirect, Route, Switch, useLocation } from "wouter";
import { QueryClientProvider, type QueryClient } from "@tanstack/react-query";
import { LiveRegionProvider } from "./components/LiveRegion";
import { LoadingState } from "./components/states";
import { NotOfferedState } from "./components/states";
import { bootView, isFullMeta, useMeta, hasCapability } from "./api/meta";
import { CapabilityApprovals, CapabilityBus, CapabilityFleetNodes, CapabilityMemory, CapabilityMemorySearchFTS, CapabilityRooms, CapabilityRoomsAlias, CapabilityRoomsAll, CapabilityRoomsDiscussion, CapabilityRoomsInvites, CapabilityRoomsOwner, CapabilityStreamTyped, type Meta } from "./generated/cockpitapi";
import { onUnauthenticated } from "./api/http";
import { markExpired } from "./api/authGate";
import { LiveProvider, type CreateEventSource } from "./live/LiveProvider";
import { AppShell } from "./shell/AppShell";
import { SignInPage } from "./shell/SignInPage";
import { defaultRoute } from "./shell/nav";
import { modeLabel } from "./shell/ModeBadge";
import { BusView } from "./views/BusView";
import { FleetBoard } from "./views/FleetBoard";
import { FleetRepos } from "./views/FleetRepos";
import { MachinePage } from "./views/MachinePage";
import { MemoryView } from "./views/MemoryView";
import { NotFound } from "./views/NotFound";
// Rooms is a route of its own: the transcript, composer and owner controls load when the owner opens it, so the
// initial route stays within its size budget (UI spec section 13).
const RoomsView = lazy(() => import("./views/RoomsView").then((m) => ({ default: m.RoomsView })));
// Approvals and its enrolment page load the same way, and exist only when /v1/meta lists the capability.
const ApprovalsView = lazy(() => import("./views/ApprovalsView").then((m) => ({ default: m.ApprovalsView })));
const EnrolView = lazy(() => import("./views/EnrolView").then((m) => ({ default: m.EnrolView })));

function MetaFailed({ onRetry }: { onRetry: () => void }) {
  return (
    <main id="main" className="boot">
      <h1 tabIndex={-1} data-route-heading>
        Cannot determine what this server offers
      </h1>
      <p role="alert">The server did not give a usable answer to GET /v1/meta, so the app cannot know which views to show.</p>
      <button type="button" className="btn btn--primary" onClick={onRetry}>
        Retry
      </button>
    </main>
  );
}

/** Routes of the shell. A view whose capability is not advertised says so, never silently disappears. */
function Routes({ meta }: { meta: Meta }) {
  const fleet = hasCapability(meta, CapabilityFleetNodes);
  const memory = hasCapability(meta, CapabilityMemory);
  const bus = hasCapability(meta, CapabilityBus);
  const search = hasCapability(meta, CapabilityMemorySearchFTS);
  const rooms = hasCapability(meta, CapabilityRooms);
  const roomsOwner = hasCapability(meta, CapabilityRoomsOwner);
  const roomsInvites = roomsOwner && hasCapability(meta, CapabilityRoomsInvites);
  // Contract 1.8: @all is written by the owner only; shown names and a discussion are shown to every reader.
  const roomsAll = roomsOwner && hasCapability(meta, CapabilityRoomsAll);
  const roomsAlias = hasCapability(meta, CapabilityRoomsAlias);
  const roomsDiscussion = hasCapability(meta, CapabilityRoomsDiscussion);
  // Phone approval: no route, no nav item and no request unless the server lists the capability (the app is then unchanged).
  const approvals = hasCapability(meta, CapabilityApprovals);
  const [location] = useLocation();
  const landing = defaultRoute(meta.capabilities);
  return (
    <Switch>
      <Route path="/">{landing ? <Redirect to={landing} replace /> : <NotFound />}</Route>
      <Route path="/signin">{landing ? <Redirect to={landing} replace /> : <NotFound />}</Route>
      <Route path="/fleet">{fleet ? <FleetBoard /> : <NotOfferedState what="Fleet" />}</Route>
      <Route path="/fleet/repos">{fleet ? <FleetRepos /> : <NotOfferedState what="Fleet" />}</Route>
      <Route path="/fleet/machines/:id">{(p) => (fleet ? <MachinePage id={decodeURIComponent(p.id)} /> : <NotOfferedState what="Fleet" />)}</Route>
      {/* One route with an optional id: the search and the open entry are one page, so its state survives opening an entry. */}
      <Route path="/memory/:id?">
        {(p) => (memory ? <MemoryView entryId={p.id === undefined ? undefined : decodeURIComponent(p.id)} searchOffered={search} fleetOffered={fleet} /> : <NotOfferedState what="Memory" />)}
      </Route>
      <Route path="/bus/:id?">
        {(p) => (bus ? <BusView messageId={p.id === undefined ? undefined : decodeURIComponent(p.id)} fleetOffered={fleet} /> : <NotOfferedState what="Bus" />)}
      </Route>
      <Route path="/rooms/:id?">
        {(p) =>
          rooms ? (
            <Suspense fallback={<LoadingState what="rooms" />}>
              <RoomsView roomId={p.id === undefined ? undefined : decodeURIComponent(p.id)} ownerOffered={roomsOwner} invitesOffered={roomsInvites} allOffered={roomsAll} aliasOffered={roomsAlias} discussionOffered={roomsDiscussion} fleetOffered={fleet} />
            </Suspense>
          ) : (
            <NotOfferedState what="Rooms" />
          )
        }
      </Route>
      {approvals ? (
        <Route path="/approvals/enrol/:id">
          {(p) => (
            <Suspense fallback={<LoadingState what="the enrollment page" />}>
              <EnrolView id={decodeURIComponent(p.id)} />
            </Suspense>
          )}
        </Route>
      ) : null}
      {approvals ? (
        <Route path="/approvals">
          <Suspense fallback={<LoadingState what="approvals" />}>
            <ApprovalsView fleetOffered={fleet} />
          </Suspense>
        </Route>
      ) : (
        // The installed app starts at /approvals (manifest.json start_url): a server without approvals sends it home.
        <Route path="/approvals">{landing ? <Redirect to={landing} replace /> : <NotFound />}</Route>
      )}
      <Route>{location ? <NotFound /> : null}</Route>
    </Switch>
  );
}

function Boot({ createEventSource }: { createEventSource?: CreateEventSource }) {
  const q = useMeta();
  const meta = q.data;
  // The first full meta fixes the version this page was loaded with (new-version banner).
  const [loadedVersion, setLoadedVersion] = useState<string | undefined>(undefined);
  const serverVersion = isFullMeta(meta) ? meta.server_version : undefined;
  if (serverVersion !== undefined && loadedVersion === undefined) setLoadedVersion(serverVersion);
  // Not reset when the session ends: this bundle was loaded once, so a server upgraded while the user was
  // signed out is still newer than the code that is running.

  useEffect(() => onUnauthenticated(markExpired), []);

  useEffect(() => {
    document.title = meta ? `Cockpit — ${modeLabel(meta.mode, window.location.host)}` : "Cockpit";
  }, [meta]);

  const view = bootView(q);
  if (view === "loading") {
    return (
      <main id="main" className="boot">
        <LoadingState what="the server's capabilities" onRetry={() => void q.refetch()} />
      </main>
    );
  }
  if (view === "failed" || !meta) return <MetaFailed onRetry={() => void q.refetch()} />;
  if (view === "sign-in") return <SignInPage mode={meta.mode} />;

  return (
    <LiveProvider streamOffered={hasCapability(meta, CapabilityStreamTyped)} createEventSource={createEventSource}>
      <AppShell meta={meta} loadedVersion={loadedVersion}>
        <Routes meta={meta} />
      </AppShell>
    </LiveProvider>
  );
}

export function App({ queryClient, createEventSource }: { queryClient: QueryClient; createEventSource?: CreateEventSource }) {
  return (
    <QueryClientProvider client={queryClient}>
      <LiveRegionProvider>
        <Boot createEventSource={createEventSource} />
      </LiveRegionProvider>
    </QueryClientProvider>
  );
}
