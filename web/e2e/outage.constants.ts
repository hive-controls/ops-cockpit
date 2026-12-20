// The app's one slow-refresh period (src/live/liveStream.ts FALLBACK_REFRESH_MS), read from the source so a change
// there moves this test with it. The test moves the browser's clock by this much; it changes no setting of the app.
import { FALLBACK_REFRESH_MS } from "../src/live/liveStream";

export const FallbackRefreshMsForTests = FALLBACK_REFRESH_MS;
