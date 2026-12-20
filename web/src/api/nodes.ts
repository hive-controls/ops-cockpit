import { useQuery } from "@tanstack/react-query";
import type { Node, NodeListResponse } from "../generated/cockpitapi";
import { request } from "./http";

export const nodesKey = ["fleet", "nodes"] as const;
export const nodeKey = (id: string) => ["fleet", "node", id] as const;

export function useNodes(enabled = true) {
  return useQuery({
    queryKey: nodesKey,
    enabled,
    queryFn: async ({ signal }): Promise<Node[]> => {
      const r = await request<NodeListResponse>("fleet.nodes.list", { signal });
      return r.nodes ?? [];
    },
  });
}

export function useNode(id: string, enabled = true) {
  return useQuery({
    queryKey: nodeKey(id),
    enabled,
    queryFn: ({ signal }) => request<Node>("fleet.nodes.get", { params: { machine_id: id }, signal }),
  });
}
