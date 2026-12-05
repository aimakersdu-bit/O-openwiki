import { describe, expect, test } from "vitest";
import { SqliteSaver } from "../../src/agent/sqlite-saver.ts";

describe("SqliteSaver rollingPrune", () => {
  test("caps checkpoints per thread and namespace during sequential puts", async () => {
    const saver = SqliteSaver.fromConnString(":memory:", {
      rollingPrune: true,
      keepCheckpointsPerNamespace: 2,
    });

    for (let step = 1; step <= 40; step += 1) {
      const id = String(step).padStart(4, "0");
      const parentId = step > 1 ? String(step - 1).padStart(4, "0") : undefined;

      await saver.put(
        {
          configurable: {
            thread_id: "thread-run",
            checkpoint_ns: "",
            checkpoint_id: parentId,
          },
        },
        {
          v: 4,
          id,
          ts: "2026-12-05T00:00:00Z",
          channel_values: {},
          channel_versions: {},
          versions_seen: {},
          pending_sends: [],
        },
        { step },
      );
      await saver.putWrites(
        {
          configurable: {
            thread_id: "thread-run",
            checkpoint_ns: "",
            checkpoint_id: id,
          },
        },
        [["messages", { step }]],
        `task-${step}`,
      );
    }

    // Subagent namespace must be pruned independently without deleting main thread checkpoints.
    for (let step = 1; step <= 10; step += 1) {
      const id = `sub-${String(step).padStart(4, "0")}`;
      const parentId =
        step > 1 ? `sub-${String(step - 1).padStart(4, "0")}` : undefined;
      await saver.put(
        {
          configurable: {
            thread_id: "thread-run",
            checkpoint_ns: "sub:1",
            checkpoint_id: parentId,
          },
        },
        {
          v: 4,
          id,
          ts: "2026-12-05T00:00:00Z",
          channel_values: {},
          channel_versions: {},
          versions_seen: {},
          pending_sends: [],
        },
        { step },
      );
    }

    const mainCheckpoints = saver.db
      .prepare(
        "SELECT checkpoint_id FROM checkpoints WHERE thread_id = ? AND checkpoint_ns = ? ORDER BY checkpoint_id",
      )
      .all("thread-run", "") as Array<{ checkpoint_id: string }>;
    expect(mainCheckpoints.map((r) => r.checkpoint_id)).toEqual([
      "0039",
      "0040",
    ]);

    const subCheckpoints = saver.db
      .prepare(
        "SELECT checkpoint_id FROM checkpoints WHERE thread_id = ? AND checkpoint_ns = ? ORDER BY checkpoint_id",
      )
      .all("thread-run", "sub:1") as Array<{ checkpoint_id: string }>;
    expect(subCheckpoints.map((r) => r.checkpoint_id)).toEqual([
      "sub-0009",
      "sub-0010",
    ]);

    // Writes kept only for surviving checkpoints (0039, 0040) and parent of 0039 (0038).
    const remainingWrites = saver.db
      .prepare(
        "SELECT checkpoint_id FROM writes WHERE thread_id = ? AND checkpoint_ns = ? ORDER BY checkpoint_id",
      )
      .all("thread-run", "") as Array<{ checkpoint_id: string }>;
    expect(remainingWrites.map((r) => r.checkpoint_id)).toEqual([
      "0038",
      "0039",
      "0040",
    ]);

    const latest = await saver.getTuple({
      configurable: { thread_id: "thread-run", checkpoint_ns: "" },
    });
    expect(latest?.checkpoint?.id).toBe("0040");
  });

  test("preserves all checkpoints when rollingPrune is disabled (default)", async () => {
    const saver = SqliteSaver.fromConnString(":memory:");

    for (let step = 1; step <= 5; step += 1) {
      const id = String(step).padStart(4, "0");
      await saver.put(
        { configurable: { thread_id: "thread-chat", checkpoint_ns: "" } },
        {
          v: 4,
          id,
          ts: "2026-12-05T00:00:00Z",
          channel_values: {},
          channel_versions: {},
          versions_seen: {},
          pending_sends: [],
        },
        { step },
      );
    }

    const countRow = saver.db
      .prepare("SELECT COUNT(*) as cnt FROM checkpoints WHERE thread_id = ?")
      .get("thread-chat") as { cnt: number };
    expect(countRow.cnt).toBe(5);
  });
});

