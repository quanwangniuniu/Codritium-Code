import { describe, expect, it } from "vitest";
import type { ProblemSession } from "./session-store";
import {
  addMissingFiles,
  applyChatSync,
  baseHashesFor,
  conflictsFromBody,
  filesToAdd,
  missingFromBody,
  recordServerHash,
  resolveConflict,
} from "./workspace-sync";

function session(over: Partial<ProblemSession> = {}): ProblemSession {
  return {
    fileContents: { "a.py": "mine" },
    originalContents: { "a.py": "starter" },
    openTabs: [{ name: "a.py", dirty: true }],
    activeTab: "a.py",
    messages: [],
    startedAt: 0,
    submissionId: null,
    ...over,
  };
}

const stored = { sessionId: "s1", hashes: { "a.py": "sha256:a1" } };

describe("baseHashesFor", () => {
  it("returns the hashes of the same backend session", () => {
    expect(baseHashesFor(session({ serverHashes: stored }), "s1")).toEqual({
      "a.py": "sha256:a1",
    });
  });

  it("ignores hashes of another session and sends {}", () => {
    expect(baseHashesFor(session({ serverHashes: stored }), "s2")).toEqual({});
    expect(baseHashesFor(session(), "s1")).toEqual({});
  });
});

describe("recordServerHash", () => {
  it("adds to the session's hashes", () => {
    const out = recordServerHash(session({ serverHashes: stored }), "s1", "b.py", "sha256:b");
    expect(out.serverHashes).toEqual({
      sessionId: "s1",
      hashes: { "a.py": "sha256:a1", "b.py": "sha256:b" },
    });
  });

  it("starts over for a new session", () => {
    const out = recordServerHash(session({ serverHashes: stored }), "s2", "b.py", "sha256:b");
    expect(out.serverHashes).toEqual({ sessionId: "s2", hashes: { "b.py": "sha256:b" } });
  });
});

describe("applyChatSync", () => {
  it("replaces the hashes with the response", () => {
    const out = applyChatSync(
      session({ serverHashes: stored }),
      "s1",
      { "a.py": "sha256:a2", "t.py": "sha256:t" },
      [],
      new Set(),
    );
    expect(out.serverHashes?.hashes).toEqual({ "a.py": "sha256:a2", "t.py": "sha256:t" });
  });

  it("keeps a hash a tool_result recorded after the request went out", () => {
    const afterToolResult = recordServerHash(session(), "s1", "a.py", "sha256:ai");
    const out = applyChatSync(afterToolResult, "s1", { "a.py": "sha256:old" }, [], new Set(["a.py"]));
    expect(out.serverHashes?.hashes["a.py"]).toBe("sha256:ai");
  });

  it("takes no server hash for a file the user created meanwhile", () => {
    // Review repro: the response lists test_a.py as missing, but the user
    // created their own test_a.py while the request was pending.
    const pending = session({ fileContents: { "a.py": "mine", "test_a.py": "user\n" } });
    const out = applyChatSync(
      pending,
      "s1",
      { "a.py": "sha256:a", "test_a.py": "sha256:server" },
      [{ path: "test_a.py", content: "server\n", hash: "sha256:server" }],
      new Set(),
    );
    expect(out.fileContents["test_a.py"]).toBe("user\n");
    expect(out.serverHashes?.hashes).toEqual({ "a.py": "sha256:a" });
  });

  it("adds a missing file with its hash", () => {
    const out = applyChatSync(
      session(),
      "s1",
      { "a.py": "sha256:a", "t.py": "sha256:t" },
      [{ path: "t.py", content: "t\n", hash: "sha256:t" }],
      new Set(),
    );
    expect(out.fileContents["t.py"]).toBe("t\n");
    expect(out.serverHashes?.hashes["t.py"]).toBe("sha256:t");
  });
});

describe("addMissingFiles", () => {
  it("adds the files and their hashes", () => {
    const out = addMissingFiles(session(), "s1", [
      { path: "test_a.py", content: "def test(): pass\n", hash: "sha256:t" },
    ]);
    expect(out.fileContents["test_a.py"]).toBe("def test(): pass\n");
    expect(out.serverHashes).toEqual({ sessionId: "s1", hashes: { "test_a.py": "sha256:t" } });
  });
});

describe("late missing_files", () => {
  const file = { path: "test_a.py", content: "server\n", hash: "sha256:server" };

  it("keeps what a tool_result applied while the response was pending", () => {
    // tool_result already wrote a newer version and its hash.
    const afterToolResult = recordServerHash(
      session({ fileContents: { "a.py": "mine", "test_a.py": "newer\n" } }),
      "s1",
      "test_a.py",
      "sha256:newer",
    );
    const out = addMissingFiles(afterToolResult, "s1", [file], new Set(["test_a.py"]));
    expect(out.fileContents["test_a.py"]).toBe("newer\n");
    expect(out.serverHashes?.hashes["test_a.py"]).toBe("sha256:newer");
  });

  it("keeps a file the user created at the same path, without a base", () => {
    const out = addMissingFiles(
      session({ fileContents: { "a.py": "mine", "test_a.py": "user\n" } }),
      "s1",
      [file],
    );
    expect(out.fileContents["test_a.py"]).toBe("user\n");
    // No base: the next sync reports a conflict for the user to resolve.
    expect(out.serverHashes?.hashes["test_a.py"]).toBeUndefined();
  });

  it("records the hash when the editor already has the same content", () => {
    const out = addMissingFiles(
      session({ fileContents: { "a.py": "mine", "test_a.py": "server\n" } }),
      "s1",
      [file],
    );
    expect(out.serverHashes?.hashes["test_a.py"]).toBe("sha256:server");
  });

  it("counts only the files it adds", () => {
    expect(
      filesToAdd({ "a.py": "x" }, [file, { ...file, path: "a.py" }, { ...file, path: "n.py" }], new Set(["n.py"])),
    ).toEqual([file]);
  });
});

describe("missingFromBody", () => {
  it("reads missing_files from a 409 submit body", () => {
    expect(
      missingFromBody({ error: "workspace_conflict", conflicts: [], missing_files: [file409(), { path: 1 }] }),
    ).toEqual([file409()]);
    expect(missingFromBody(null)).toEqual([]);
  });
});

function file409() {
  return { path: "t.py", content: "t\n", hash: "sha256:t" };
}

describe("resolveConflict", () => {
  const conflict = { path: "a.py", server_content: "ai", server_hash: "sha256:ai" };

  it("takes the server version", () => {
    const out = resolveConflict(session(), "s1", conflict, "server");
    expect(out.fileContents["a.py"]).toBe("ai");
    expect(out.serverHashes?.hashes["a.py"]).toBe("sha256:ai");
  });

  it("keeps mine but moves the base so the next sync writes it", () => {
    const out = resolveConflict(session(), "s1", conflict, "mine");
    expect(out.fileContents["a.py"]).toBe("mine");
    expect(out.serverHashes?.hashes["a.py"]).toBe("sha256:ai");
  });
});

describe("conflictsFromBody", () => {
  it("reads well-formed conflicts and drops the rest", () => {
    expect(
      conflictsFromBody({
        error: "workspace_conflict",
        conflicts: [
          { path: "a.py", server_content: "x", server_hash: "sha256:x" },
          { path: "b.py" },
        ],
      }),
    ).toEqual([{ path: "a.py", server_content: "x", server_hash: "sha256:x" }]);
    expect(conflictsFromBody("nope")).toEqual([]);
  });
});
