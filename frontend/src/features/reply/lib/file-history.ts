import { applyPatch, type Patch } from "./diff-engine";

// An edit that was carried out, and its file before it: undefined when there
// was none, null when the recording does not tell.
interface Applied {
  id: string;
  before: () => string | null | undefined;
}

// The files of a session while it is replayed, and the patches that made them.
export class FileHistory {
  readonly patches: Patch[] = [];
  private readonly files: Record<string, string>;
  // Files whose content is not known for certain: a change was not recorded.
  private readonly unsure = new Set<string>();
  private readonly applied = new Map<string, Applied[]>();
  private readonly paths = new Map<string, string>();

  constructor(starter: Record<string, string>) {
    this.files = { ...starter };
  }

  // The file as the replay shows it.
  get(path: string): string | undefined {
    return this.files[path];
  }

  // The file as it was: null when what the replay shows may not be that.
  certain(path: string): string | null | undefined {
    return this.unsure.has(path) ? null : this.files[path];
  }

  pathOf(id: string): string | undefined {
    return this.paths.get(id);
  }

  // Defer hashing until a revert actually needs the original file.
  edit(id: string, patch: Patch, before: Applied["before"]): void {
    const path = patch.file_path;
    this.paths.set(id, path);
    const edits = this.applied.get(path) ?? [];
    edits.push({ id, before });
    this.applied.set(path, edits);
    this.apply(patch);
  }

  // Takes the edit `id` back out of a file. That is only certain for the last
  // edit made to it; otherwise the file is marked as not known.
  revert(id: string, seq: number, file_path: string, restored?: string): void {
    const edits = this.applied.get(file_path) ?? [];
    const last = edits.at(-1);
    if (last?.id !== id) return this.lose(seq, file_path);
    const before = restored ?? last.before();
    if (before === null) return this.lose(seq, file_path);
    edits.pop();
    this.apply(
      before === undefined
        ? { seq, file_path, removed: true }
        : { seq, file_path, content: before },
    );
  }

  // The file was changed, but not recorded how.
  lose(seq: number, file_path: string): void {
    this.applied.delete(file_path);
    this.apply({ seq, file_path, content: null });
  }

  private apply(patch: Patch): void {
    this.patches.push(patch);
    if (!applyPatch(this.files, patch)) this.unsure.add(patch.file_path);
    // A snippet leaves the rest of the file as uncertain as it was.
    else if (!("before" in patch)) this.unsure.delete(patch.file_path);
  }
}
