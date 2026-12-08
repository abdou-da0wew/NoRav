import assert from "node:assert/strict";
import test from "node:test";
import vm from "node:vm";
import { createProfileBridgeScript } from "../src/profile-bridge.js";

test("builds a parseable, origin-bound profile bridge", () => {
  const script = createProfileBridgeScript("https://dashboard.example");

  assert.doesNotThrow(() => new Function(script));
  assert.match(script, /var DASHBOARD_ORIGIN="https:\/\/dashboard\.example";/);
  assert.match(script, /window\.parent\.postMessage\(message,DASHBOARD_ORIGIN\)/);
  assert.match(script, /norav:profile:get/);
  assert.match(script, /norav:profile:set/);
  assert.match(script, /norav-profile-token/);
  assert.doesNotMatch(script, /,\s*'\*'\);/);
});

test("normalizes dashboard URLs to their exact origin", () => {
  const script = createProfileBridgeScript("https://dashboard.example:443/path");

  assert.match(script, /var DASHBOARD_ORIGIN="https:\/\/dashboard\.example";/);
  assert.doesNotMatch(script, /dashboard\.example\/path/);
});

test("binds cookie fallback to Hammerhead destination, scrubs token, and syncs", () => {
  const posted: Array<{
    type: string;
    site: string;
    token: string;
    requestId: string;
    payload: unknown;
  }> = [];
  const listeners = new Map<string, Array<(event?: unknown) => void>>();
  const storeData = new Map<string, string>();
  let hhCookieJar = "theme=light";
  let rawBrowserCookie =
    "__norav_profile_site__=signed-tok; norav_sid=secret-sid; extra=1";

  class FakeStorageWrapper {
    get length(): number {
      return storeData.size;
    }
    key(index: number): string | null {
      return Array.from(storeData.keys())[index] ?? null;
    }
    getItem(key: string): string | null {
      return storeData.get(key) ?? null;
    }
    setItem(key: string, value: string): void {
      storeData.set(key, String(value));
    }
    removeItem(key: string): void {
      storeData.delete(key);
    }
    clear(): void {
      storeData.clear();
    }
  }

  const hhLocal = new FakeStorageWrapper();
  const hhSession = new FakeStorageWrapper();
  const parentWindow = {
    postMessage(message: unknown, targetOrigin: string) {
      assert.equal(targetOrigin, "https://dashboard.example");
      posted.push(message as (typeof posted)[number]);
    },
  };

  class FakeDocument {
    get cookie(): string {
      return rawBrowserCookie;
    }
    set cookie(value: string) {
      if (value.includes("Max-Age=0")) {
        rawBrowserCookie = "norav_sid=secret-sid; extra=1";
      } else {
        rawBrowserCookie = value;
      }
    }
    getElementsByName(): never[] {
      return [];
    }
  }

  const doc = new FakeDocument();
  const win: Record<string, unknown> = {
    parent: parentWindow,
    Document: FakeDocument,
    document: doc,
    location: new URL("https://proxy.example:8099/eng123/https://app.example/login"),
    "%hammerhead%": {
      sandbox: {
        storage: { localStorage: hhLocal, sessionStorage: hhSession },
        cookie: {
          getCookie: () => hhCookieJar,
          setCookie: (_doc: unknown, pair: string) => {
            hhCookieJar = pair;
          },
        },
      },
    },
    addEventListener(name: string, fn: (event?: unknown) => void) {
      const list = listeners.get(name) ?? [];
      list.push(fn);
      listeners.set(name, list);
    },
  };
  win.window = win;

  const context = vm.createContext({
    ...win,
    URL,
    setTimeout,
    clearTimeout,
  });

  vm.runInContext(createProfileBridgeScript("https://dashboard.example"), context);

  // Initial get uses destination origin (https://app.example), NOT proxy origin,
  // and scrubs __norav_profile_site__ from raw browser cookies.
  assert.equal(posted.length, 1);
  assert.equal(posted[0]?.type, "norav:profile:get");
  assert.equal(posted[0]?.site, "https://app.example");
  assert.equal(posted[0]?.token, "signed-tok");
  assert.equal(rawBrowserCookie.includes("__norav_profile_site__"), false);

  // Failed get must not overwrite saved server state.
  const reqId = posted[0]?.requestId ?? "";
  for (const fn of listeners.get("message") ?? []) {
    fn({
      origin: "https://dashboard.example",
      source: parentWindow,
      data: {
        type: "norav:profile:data",
        requestId: reqId,
        state: null,
        failed: true,
      },
    });
  }
  assert.equal(posted.length, 1);

  // Immediate mutation followed by pagehide flushes synchronously before navigation.
  hhLocal.setItem("jwt", "abc123");
  for (const fn of listeners.get("pagehide") ?? []) {
    fn();
  }
  assert.equal(posted.length, 2);
  assert.equal(posted[1]?.type, "norav:profile:set");
  assert.equal(posted[1]?.site, "https://app.example");
  const snapshot = posted[1]?.payload as {
    local: Record<string, string>;
    cookies: string;
  };
  assert.deepEqual({ ...snapshot.local }, { jwt: "abc123" });
  assert.equal(snapshot.cookies, "theme=light");
});
