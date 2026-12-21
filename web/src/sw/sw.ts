// The service worker, built to /sw.js (a fixed name, scope "/") by vite.config.ts as one classic script with no imports.
// Its handlers are in worker.ts; this file only hands them the worker's global scope.
import { attach, type SwScope } from "./worker";

attach(self as unknown as SwScope);
