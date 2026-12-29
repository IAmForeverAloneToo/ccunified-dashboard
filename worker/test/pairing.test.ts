import { afterAll, beforeAll, describe, expect, test } from "vitest";
import { jsonInit, payload, startWorker, type TestUser, type TestWorker } from "./harness";

let w: TestWorker;
let admin: TestUser;
let viewer: TestUser;
let ipCounter = 0;

beforeAll(async () => {
  w = await startWorker();
  admin = await w.createUser({ role: "admin" });
  viewer = await w.createUser({ role: "viewer" });
});
afterAll(() => w.dispose());

interface Started {
  device_code: string;
  user_code: string;
  verification_url: string;
  expires_in: number;
  interval: number;
}

async function start(name = "Laptop", ip = `203.0.113.${++ipCounter}`) {
  const res = await w.fetch(
    "/agent/pair/start",
    jsonInit(
      "POST",
      {
        machine_name: name,
        os: "linux",
        arch: "amd64",
        agent_version: "0.1.0",
        sync_interval_minutes: 15,
      },
      { headers: { "cf-connecting-ip": ip } },
    ),
  );
  return { res, body: res.status === 200 ? ((await res.json()) as Started) : undefined };
}

const poll = async (device_code: string) => {
  const res = await w.fetch("/agent/pair/poll", jsonInit("POST", { device_code }));
  return { status: res.status, body: (await res.json()) as Record<string, unknown> };
};
const approve = (user_code: string, name?: string, who: TestUser = admin) =>
  w.fetch("/api/pairing/approve", {
    ...jsonInit("POST", name ? { user_code, name } : { user_code }),
    cookie: who.cookie,
  });

describe("pairing a new machine", () => {
  test("full flow: start, wait, approve, receive the upload key once, upload", async () => {
    const { body: started } = await start("Workstation");
    if (!started) throw new Error("start failed");
    expect(started.user_code).toMatch(/^[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}$/);
    expect(started.verification_url).toBe("http://localhost/approve");
    expect(started.expires_in).toBe(600);
    expect(started.interval).toBe(5);

    expect((await poll(started.device_code)).body).toEqual({ status: "pending" });

    const list = (await (await w.fetch("/api/pairing", { cookie: admin.cookie })).json()) as {
      requests: { machine_name: string; key: unknown }[];
    };
    expect(list.requests).toContainEqual(
      expect.objectContaining({ machine_name: "Workstation", key: null }),
    );
    // Neither secret: the code is read off the machine's screen.
    expect(JSON.stringify(list)).not.toContain(started.device_code);
    expect(JSON.stringify(list)).not.toContain(started.user_code);

    // Typed loosely by the admin.
    const res = await approve(started.user_code.toLowerCase().replace("-", " "));
    expect(res.status).toBe(200);

    const done = await poll(started.device_code);
    expect(done.body).toMatchObject({
      status: "approved",
      machine: { name: "Workstation" },
      timezone: "UTC",
    });
    const token = done.body.token as string;
    expect(token).toMatch(/^ccu_m_[A-Za-z0-9_-]{43}$/);

    expect((await poll(started.device_code)).body).toEqual({ status: "expired" });

    const up = await w.fetch(
      "/agent/ingest",
      jsonInit("POST", payload(), { headers: { authorization: `Bearer ${token}` } }),
    );
    expect(up.status).toBe(200);
    const [machine] = await w.sql(
      "SELECT os, sync_interval_minutes FROM machines WHERE name = 'Workstation'",
    );
    expect(machine).toMatchObject({ os: "windows", sync_interval_minutes: 30 });
  });

  test("viewers cannot see or approve requests", async () => {
    const { body } = await start();
    expect((await w.fetch("/api/pairing", { cookie: viewer.cookie })).status).toBe(403);
    expect((await approve(body?.user_code ?? "", undefined, viewer)).status).toBe(403);
  });

  test("denied requests stay denied", async () => {
    const { body } = await start();
    if (!body) throw new Error("start failed");
    const res = await w.fetch("/api/pairing/deny", {
      ...jsonInit("POST", { user_code: body.user_code }),
      cookie: admin.cookie,
    });
    expect(res.status).toBe(200);
    expect((await poll(body.device_code)).body).toEqual({ status: "denied" });
    expect((await approve(body.user_code)).status).toBe(404);
  });

  test("requests expire after 10 minutes", async () => {
    const { body } = await start();
    if (!body) throw new Error("start failed");
    await w.sql("UPDATE pairing_requests SET expires_at = 1 WHERE user_code = ?1", body.user_code);
    expect((await poll(body.device_code)).body).toEqual({ status: "expired" });
    expect((await approve(body.user_code)).status).toBe(404);
  });

  test("a name already in use must be changed when approving", async () => {
    await w.createMachine({ name: "Duplicate" });
    const { body } = await start("duplicate");
    if (!body) throw new Error("start failed");
    const taken = await approve(body.user_code);
    expect(taken.status).toBe(409);
    expect(await taken.json()).toEqual({ error: "name_taken", name: "duplicate" });
    expect((await approve(body.user_code, "Duplicate 2")).status).toBe(200);
    expect((await poll(body.device_code)).body).toMatchObject({ machine: { name: "Duplicate 2" } });
  });

  test("bad codes are rejected", async () => {
    expect((await approve("not-a-code")).status).toBe(400);
    expect((await approve("AAAA-AAAA")).status).toBe(404);
    expect((await poll("no-such-device-code")).status).toBe(404);
  });

  test("one address can start at most 5 requests per 10 minutes", async () => {
    const ip = "192.0.2.200";
    for (let i = 0; i < 5; i++) expect((await start(`spam-${i}`, ip)).res.status).toBe(200);
    expect((await start("spam-6", ip)).res.status).toBe(429);
  });

  test("at most 20 requests can be waiting at once", async () => {
    await w.sql("UPDATE pairing_requests SET expires_at = 1 WHERE status = 'pending'");
    for (let i = 0; i < 20; i++) expect((await start(`flood-${i}`)).res.status).toBe(200);
    const res = await start("flood-21");
    expect(res.res.status).toBe(429);
    expect(await res.res.json()).toEqual({ error: "too_many_pending" });
  });
});

describe("a machine taking the place of one the dashboard has", () => {
  // Earlier tests leave the queue of waiting machines full.
  beforeAll(() => w.sql("UPDATE pairing_requests SET expires_at = 1 WHERE status = 'pending'"));
  const takeOver = (user_code: string, replaces: string, who: TestUser = admin, extra = {}) =>
    w.fetch("/api/pairing/approve", {
      ...jsonInit("POST", { user_code, replaces, ...extra }),
      cookie: who.cookie,
    });
  const upload = (token: string, tokens = 100) =>
    w.fetch(
      "/agent/ingest",
      jsonInit(
        "POST",
        payload({
          days: [
            {
              date: "2026-10-12",
              source: "claude",
              models: [
                {
                  model: "claude-opus-5-5",
                  input_tokens: tokens,
                  output_tokens: 0,
                  cache_creation_tokens: 0,
                  cache_read_tokens: 0,
                  cost_usd: 1,
                },
              ],
            },
          ],
        }),
        { headers: { authorization: `Bearer ${token}` } },
      ),
    );
  const machineRow = async (id: string) =>
    (
      await w.sql(
        "SELECT name, department_id, owner_id, revoked_at, removed_at, last_seen_at, agent_version FROM machines WHERE id = ?1",
        id,
      )
    )[0];
  const usage = async (id: string) =>
    w.sql("SELECT day, input_tokens FROM usage_daily WHERE machine_id = ?1", id);

  test("a re-imaged machine keeps the entry, department, owner and history of the one it replaces", async () => {
    const dept = await w.createDepartment(`Re-imaged ${Date.now()}`);
    const owner = await w.createUser({ role: null, departments: [{ id: dept, role: "member" }] });
    const old = await w.createMachine({ name: "Old PC", department: dept, owner: owner.id });
    expect((await upload(old.token, 100)).status).toBe(200);
    // Revoked and removed with its usage kept, as after the computer was wiped.
    await w.sql(
      "UPDATE machines SET revoked_at = 1, removed_at = 2, last_seen_at = 3 WHERE id = ?1",
      old.id,
    );

    const { body: started } = await start("NEW-IMAGE");
    if (!started) throw new Error("start failed");
    const res = await takeOver(started.user_code, old.id);
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ ok: true, name: "Old PC", replaces: old.id });

    const done = await poll(started.device_code);
    expect(done.body).toMatchObject({
      status: "approved",
      machine: { id: old.id, name: "Old PC" },
    });
    expect(await machineRow(old.id)).toEqual({
      name: "Old PC",
      department_id: dept,
      owner_id: owner.id,
      revoked_at: null,
      removed_at: null,
      last_seen_at: null,
      agent_version: "0.1.0",
    });
    // Uploading the same day again replaces it: nothing is counted twice.
    expect((await upload(done.body.token as string, 150)).status).toBe(200);
    expect(await usage(old.id)).toEqual([{ day: "2026-10-12", input_tokens: 150 }]);
    // The old key stays revoked.
    expect((await upload(old.token)).status).toBe(401);
  });

  test("an active machine's old key stops working once the new one collects its key", async () => {
    const old = await w.createMachine({ name: "Desk PC" });
    const { body: started } = await start("Desk PC");
    if (!started) throw new Error("start failed");
    // Its own name isn't a clash.
    expect(await (await takeOver(started.user_code, old.id)).json()).toMatchObject({
      name: "Desk PC",
    });
    expect((await upload(old.token)).status).toBe(200);
    const done = await poll(started.device_code);
    expect(done.body).toMatchObject({ machine: { id: old.id } });
    await w.sql("UPDATE machines SET last_seen_at = NULL WHERE id = ?1", old.id);
    expect((await upload(old.token)).status).toBe(401);
    expect((await upload(done.body.token as string)).status).toBe(200);
  });

  test("a revoked machine whose name another machine has since gets a number", async () => {
    const old = await w.createMachine({ name: "Lab PC" });
    await w.sql("UPDATE machines SET revoked_at = 1 WHERE id = ?1", old.id);
    await w.createMachine({ name: "Lab PC" });
    const { body: started } = await start("whatever");
    if (!started) throw new Error("start failed");
    expect(await (await takeOver(started.user_code, old.id)).json()).toMatchObject({
      name: "Lab PC-2",
    });
    expect((await poll(started.device_code)).body).toMatchObject({
      machine: { id: old.id, name: "Lab PC-2" },
    });
  });

  test("a machine deleted before the new one collects its key: it joins as new", async () => {
    const old = await w.createMachine({ name: "Gone PC" });
    const { body: started } = await start("Gone PC");
    if (!started) throw new Error("start failed");
    expect((await takeOver(started.user_code, old.id)).status).toBe(200);
    await w.sql("DELETE FROM machines WHERE id = ?1", old.id);
    const done = await poll(started.device_code);
    expect(done.body).toMatchObject({ status: "approved", machine: { name: "Gone PC" } });
    expect((done.body.machine as { id: string }).id).not.toBe(old.id);
  });

  test("only machines the approver manages, one request each, and nothing else changed", async () => {
    const managed = await w.createDepartment(`Managed ${Date.now()}`);
    const other = await w.createDepartment(`Other ${Date.now()}`);
    const manager = await w.createUser({
      role: null,
      departments: [{ id: managed, role: "manager" }],
    });
    const theirs = await w.createMachine({ name: "Theirs", department: managed });
    const notTheirs = await w.createMachine({ name: "Not theirs", department: other });
    const { body: a } = await start("A");
    const { body: b } = await start("B");
    if (!a || !b) throw new Error("start failed");
    let res = await takeOver(a.user_code, notTheirs.id, manager);
    expect(res.status).toBe(403);
    res = await takeOver(a.user_code, "no-such-machine");
    expect(await res.json()).toMatchObject({ error: "machine_not_found" });
    // It keeps the machine's name, department and owner: none can be given.
    res = await takeOver(a.user_code, theirs.id, admin, { name: "Renamed" });
    expect(res.status).toBe(400);
    expect((await takeOver(a.user_code, theirs.id, manager)).status).toBe(200);
    // Another request can't be promised the same machine.
    res = await takeOver(b.user_code, theirs.id);
    expect(res.status).toBe(409);
    expect(await res.json()).toMatchObject({ error: "already_replaced", machine_id: theirs.id });
  });
});
