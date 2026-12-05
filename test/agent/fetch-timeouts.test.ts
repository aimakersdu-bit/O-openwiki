import { describe, expect, test, vi } from "vitest";

const { agentConfigs, MockAgent, setGlobalDispatcher } = vi.hoisted(() => {
  const configs: unknown[] = [];
  class HoistedMockAgent {
    constructor(opts: unknown) {
      configs.push(opts);
    }
  }
  return {
    agentConfigs: configs,
    MockAgent: HoistedMockAgent,
    setGlobalDispatcher: vi.fn(),
  };
});

vi.mock("undici", () => ({
  Agent: MockAgent,
  setGlobalDispatcher,
}));

import { applyNodeFetchTimeouts } from "../../src/agent/index.ts";

describe("applyNodeFetchTimeouts", () => {
  test("configures undici global dispatcher even when timeoutMs <= 300_000", async () => {
    await applyNodeFetchTimeouts(120_000);
    await applyNodeFetchTimeouts(300_000);
    await applyNodeFetchTimeouts(0);
    await applyNodeFetchTimeouts(-5);

    expect(agentConfigs).toEqual([
      { headersTimeout: 120_000, bodyTimeout: 120_000 },
      { headersTimeout: 300_000, bodyTimeout: 300_000 },
    ]);
    expect(setGlobalDispatcher).toHaveBeenCalledTimes(2);
  });
});
