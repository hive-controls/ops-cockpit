import type { ChildProcess } from "node:child_process";
export const BEHIND: number;
export const TLS_SHIFT: number;
export function listenFor(base: string): { listen: string; flags: string[] };
export function startTlsFront(base: string): ChildProcess | undefined;
