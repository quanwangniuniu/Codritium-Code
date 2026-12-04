// contentHash fingerprints file contents exactly like the backend's
// llm.ContentHash ("sha256:<hex>" of the UTF-8 bytes), so the editor and
// the backend can tell whether they hold the same version of a file.
export async function contentHash(content: string): Promise<string> {
  const bytes = new TextEncoder().encode(content);
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  const hex = Array.from(new Uint8Array(digest), (b) =>
    b.toString(16).padStart(2, "0"),
  ).join("");
  return `sha256:${hex}`;
}
