import { createCipheriv, createDecipheriv, createHash, randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { chmod, mkdir, readFile, rename, writeFile } from "node:fs/promises";
import { dirname } from "node:path";

export interface PersistedEngineSession {
  readonly engineId: string;
  readonly cookieJar: string;
  readonly lastUsed: number;
}

interface EncryptedState {
  readonly version: 1;
  readonly nonce: string;
  readonly ciphertext: string;
}

/**
 * Encrypted on-disk state for destination cookies and stable engine IDs.
 *
 * A stable engine ID is also what lets Hammerhead find browser-side local
 * storage after the sidecar is restarted. The cookie jar contains login
 * cookies, so the entire file is encrypted with a key derived from the
 * already-secret access-key file.
 */
export class SessionPersistence {
  private readonly key: Buffer;
  private writeChain: Promise<void> = Promise.resolve();

  constructor(
    private readonly stateFile: string,
    keyFile: string,
  ) {
    const accessKey = readFileSync(keyFile, "utf8").trim();
    this.key = createHash("sha256")
      .update(`norav-engine-state-v1:${accessKey}`)
      .digest();
  }

  async load(): Promise<Map<string, PersistedEngineSession>> {
    const result = new Map<string, PersistedEngineSession>();
    let encoded: Buffer;

    try {
      encoded = await readFile(this.stateFile);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") {
        return result;
      }
      throw error;
    }

    const state = JSON.parse(encoded.toString("utf8")) as EncryptedState;
    if (state.version !== 1) {
      throw new Error(`Unsupported engine state version ${state.version}`);
    }

    const nonce = Buffer.from(state.nonce, "base64url");
    const ciphertext = Buffer.from(state.ciphertext, "base64url");
    const decipher = createDecipheriv("aes-256-gcm", this.key, nonce);
    const authTag = ciphertext.subarray(ciphertext.length - 16);
    const encrypted = ciphertext.subarray(0, ciphertext.length - 16);
    decipher.setAuthTag(authTag);
    const plain = Buffer.concat([decipher.update(encrypted), decipher.final()]);
    const entries = JSON.parse(plain.toString("utf8")) as Record<
      string,
      PersistedEngineSession
    >;

    for (const [owner, entry] of Object.entries(entries)) {
      if (
        owner.length >= 32 &&
        owner.length <= 128 &&
        typeof entry.engineId === "string" &&
        entry.engineId.length > 0 &&
        typeof entry.cookieJar === "string" &&
        typeof entry.lastUsed === "number"
      ) {
        result.set(owner, entry);
      }
    }

    return result;
  }

  save(entries: ReadonlyMap<string, PersistedEngineSession>): Promise<void> {
    const snapshot = new Map(entries);
    const write = this.writeChain.then(() => this.write(snapshot));
    this.writeChain = write.catch(() => undefined);
    return write;
  }

  private async write(
    entries: ReadonlyMap<string, PersistedEngineSession>,
  ): Promise<void> {
    const nonce = randomBytes(12);
    const cipher = createCipheriv("aes-256-gcm", this.key, nonce);
    const encrypted = Buffer.concat([
      cipher.update(JSON.stringify(Object.fromEntries(entries)), "utf8"),
      cipher.final(),
    ]);
    const ciphertext = Buffer.concat([encrypted, cipher.getAuthTag()]);
    const state: EncryptedState = {
      version: 1,
      nonce: nonce.toString("base64url"),
      ciphertext: ciphertext.toString("base64url"),
    };

    await mkdir(dirname(this.stateFile), { recursive: true, mode: 0o700 });
    await chmod(dirname(this.stateFile), 0o700);
    const temporary = `${this.stateFile}.tmp`;
    await writeFile(temporary, `${JSON.stringify(state)}\n`, {
      mode: 0o600,
    });
    await rename(temporary, this.stateFile);
  }
}
