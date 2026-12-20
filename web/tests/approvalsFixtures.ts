// Phone approval test data: made-up machines, commands and keys only.
import type { Enrolment } from "../src/generated/cockpitapi";
import type { ApprovalWithHints } from "../src/approvals/model";

const b64 = (n: number, fill: number) => btoa(String.fromCharCode(...new Array(n).fill(fill))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");

export function exampleApproval(over: Partial<ApprovalWithHints> = {}): ApprovalWithHints {
  const now = Date.now();
  return {
    approval_code: "1a2b3c4d",
    challenge: b64(32, 7),
    command_digest: "ab".repeat(32),
    command_text: "git push --force origin feature",
    created_at: new Date(now - 5_000).toISOString().replace(/\.\d+Z$/, "Z"),
    expires_at: new Date(now + 295_000).toISOString().replace(/\.\d+Z$/, "Z"),
    folder: "web/src",
    harness: "claude",
    machine_id: "M1",
    repo_name: "example-repo",
    request_id: "0123456789abcdef0123456789abcdef",
    rules: [{ rule_id: "git-force-push", words: "force push" }],
    session_hint: "abcd1234",
    state: "pending",
    machine_status: [],
    received_at: new Date(now - 4_000).toISOString(),
    uploader: "machine",
    rp_id: "cockpit.example.test",
    credential_ids: [b64(16, 1), b64(16, 2)],
    ...over,
  };
}

export function exampleEnrolment(over: Partial<Enrolment> = {}): Enrolment {
  const now = Date.now();
  return {
    created_at: new Date(now - 2_000).toISOString().replace(/\.\d+Z$/, "Z"),
    enrolment_id: "fedcba9876543210fedcba9876543210",
    expires_at: new Date(now + 298_000).toISOString().replace(/\.\d+Z$/, "Z"),
    label: "workstation-a",
    machine_id: "M1",
    pop_challenge: b64(32, 9),
    reg_challenge: b64(32, 8),
    rp_id: "cockpit.example.test",
    state: "open",
    received_at: new Date(now - 1_000).toISOString(),
    ...over,
  };
}
