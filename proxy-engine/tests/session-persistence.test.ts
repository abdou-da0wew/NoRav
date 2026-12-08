import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { SessionPersistence } from "../src/session-persistence.js";

test("encrypts and restores engine session state", async () => {
  const directory = await mkdtemp(join(tmpdir(), "norav-state-test-"));
  const keyFile = join(directory, "access.key");
  const stateFile = join(directory, "engine-sessions.enc");
  const key = randomBytes(48).toString("base64url");
  await writeFile(keyFile, key, { mode: 0o600 });

  const persistence = new SessionPersistence(stateFile, keyFile);
  const owner = randomBytes(32).toString("hex");
  await persistence.save(
    new Map([
      [
        owner,
        {
          engineId: "stable-engine-id",
          cookieJar: "secret-login-cookie",
          lastUsed: Date.now(),
        },
      ],
    ]),
  );

  const encrypted = await readFile(stateFile, "utf8");
  assert.equal(encrypted.includes(owner), false);
  assert.equal(encrypted.includes("secret-login-cookie"), false);

  const restored = await persistence.load();
  assert.equal(restored.get(owner)?.engineId, "stable-engine-id");
  assert.equal(restored.get(owner)?.cookieJar, "secret-login-cookie");

  await rm(directory, { recursive: true, force: true });
});
