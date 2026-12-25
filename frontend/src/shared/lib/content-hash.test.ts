import { describe, expect, it } from "vitest";
import { contentHash } from "./content-hash";

describe("contentHash", () => {
  it("matches the backend's sha256 format", async () => {
    // Same value as backend TestContentHash.
    expect(await contentHash("")).toBe(
      "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    );
  });

  it("hashes UTF-8 bytes, like Go strings", async () => {
    // printf 'é' | shasum -a 256  (bytes 0xC3 0xA9)
    expect(await contentHash("é")).toBe(
      "sha256:4a99557e4033c3539de2eb65472017cad5f9557f7a0625a09f1c3f6e2ba69c4c",
    );
  });
});
