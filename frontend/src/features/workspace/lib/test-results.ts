import type { StreamEnvelope } from "../types";

type Status = "passed" | "failed" | "error";
type TestCase = { name: string; status: Status | "skipped"; message?: string };

export interface TestReport {
  trigger: "agent" | "candidate";
  status: Status;
  passed: number;
  failed: number;
  errors: number;
  duration_ms: number;
  cases: TestCase[];
  stdout: string;
  stderr: string;
  error_code?: string;
}

function isStatus(value: unknown): value is Status {
  return value === "passed" || value === "failed" || value === "error";
}

function isCase(value: unknown): value is TestCase {
  return !!value && typeof value === "object" &&
    "name" in value && typeof value.name === "string" &&
    "status" in value && (isStatus(value.status) || value.status === "skipped") &&
    (!("message" in value) || typeof value.message === "string");
}

function isReport(value: Record<string, unknown>): value is Record<string, unknown> & TestReport {
  return (value.trigger === "agent" || value.trigger === "candidate") &&
    isStatus(value.status) && typeof value.stdout === "string" && typeof value.stderr === "string" &&
    (value.error_code === undefined || typeof value.error_code === "string") &&
    [value.passed, value.failed, value.errors, value.duration_ms].every(
      n => typeof n === "number" && Number.isSafeInteger(n) && n >= 0,
    ) &&
    Array.isArray(value.cases) && value.cases.every(isCase) &&
    (value.cases.length > 0 || value.status === "error");
}

export function readRun(env: StreamEnvelope, sessionId: string | null) {
  if (env.kind !== "test_executed" || !sessionId || env.session_id !== sessionId ||
      !Number.isSafeInteger(env.seq) || !env.payload || !isReport(env.payload)) return null;
  return { sessionId, seq: env.seq, report: env.payload };
}
