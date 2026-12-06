import type { Proxy as HammerheadProxy } from "testcafe-hammerhead";
import {
  type PersistedEngineSession,
  SessionPersistence,
} from "./session-persistence.js";
import { NoRavSession } from "./session.js";

export interface SessionEntry {
  readonly session: NoRavSession;
  readonly engineId: string;
  lastUsed: number;
}

type SessionProxy = Pick<HammerheadProxy, "closeSession">;

type CookieJarState = {
  serializeJar(): string;
  setJar(serialized: string): void;
};

export class SessionRegistry {
  private readonly sessionsByOwner = new Map<string, SessionEntry>();
  private readonly sessionsByEngine = new Map<string, SessionEntry>();
  private readonly persisted = new Map<string, PersistedEngineSession>();

  constructor(
    private readonly proxy: SessionProxy,
    private readonly persistence?: SessionPersistence,
  ) {}

  async initialize(): Promise<void> {
    if (!this.persistence) {
      return;
    }

    const entries = await this.persistence.load();
    for (const [owner, entry] of entries) {
      this.persisted.set(owner, entry);
      const session = new NoRavSession();
      session.id = entry.engineId;
      (session.cookies as unknown as CookieJarState).setJar(entry.cookieJar);
      session.disableCrossDomainForNoRav();
      const restored: SessionEntry = {
        session,
        engineId: entry.engineId,
        lastUsed: entry.lastUsed,
      };
      this.sessionsByOwner.set(owner, restored);
      this.sessionsByEngine.set(entry.engineId, restored);
    }
  }

  get size(): number {
    return this.sessionsByOwner.size;
  }

  createOrGet(ownerSession: string): SessionEntry {
    let entry = this.sessionsByOwner.get(ownerSession);

    if (!entry) {
      const session = new NoRavSession();
      const saved = this.persisted.get(ownerSession);
      if (saved) {
        session.id = saved.engineId;
        (session.cookies as unknown as CookieJarState).setJar(saved.cookieJar);
      }
      session.disableCrossDomainForNoRav();
      entry = {
        session,
        engineId: session.id,
        lastUsed: Date.now(),
      };

      this.sessionsByOwner.set(ownerSession, entry);
      this.sessionsByEngine.set(entry.engineId, entry);
    }

    this.touch(entry);
    return entry;
  }

  touchByProxyUrl(url: string | undefined): void {
    const firstSegment = (url ?? "").split("?")[0]?.split("/").filter(Boolean)[0];

    if (!firstSegment) {
      return;
    }

    const engineId = firstSegment.split("!")[0] ?? "";
    const entry = this.sessionsByEngine.get(engineId);

    if (entry) {
      this.touch(entry);
    }
  }

  remove(ownerSession: string): boolean {
    const entry = this.sessionsByOwner.get(ownerSession);

    if (!entry) {
      return false;
    }

    this.sessionsByOwner.delete(ownerSession);
    this.sessionsByEngine.delete(entry.engineId);
    this.persisted.delete(ownerSession);
    void this.persistence?.save(this.persisted).catch(() => undefined);
    this.proxy.closeSession(entry.session);
    return true;
  }

  removeExpired(lifetimeMs: number, now = Date.now()): number {
    const cutoff = now - lifetimeMs;
    let removed = 0;

    for (const [ownerSession, entry] of this.sessionsByOwner) {
      if (entry.lastUsed < cutoff && this.remove(ownerSession)) {
        removed += 1;
      }
    }

    return removed;
  }

  async persistAll(): Promise<void> {
    if (!this.persistence) {
      return;
    }

    for (const [owner, entry] of this.sessionsByOwner) {
      const cookieJar = (
        entry.session.cookies as unknown as CookieJarState
      ).serializeJar();
      this.persisted.set(owner, {
        engineId: entry.engineId,
        cookieJar,
        lastUsed: entry.lastUsed,
      });
    }
    await this.persistence.save(this.persisted);
  }

  closeAll(): void {
    for (const ownerSession of this.sessionsByOwner.keys()) {
      this.remove(ownerSession);
    }
  }

  private touch(entry: SessionEntry): void {
    entry.lastUsed = Date.now();
  }
}
