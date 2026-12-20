export interface Leaf { path: string[]; type: string; value: string | { light: string; dark: string } }
export function flatten(tree: unknown, path?: string[]): Leaf[];
export function compile(tokens: unknown): string;
