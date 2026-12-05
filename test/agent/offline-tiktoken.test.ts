import { encodingForModel, getEncoding } from "@langchain/core/utils/tiktoken";
import { describe, expect, test } from "vitest";
import { installOfflineTiktokenFetch } from "../../src/agent/offline-tiktoken.ts";

describe("installOfflineTiktokenFetch", () => {
  test("serves tiktoken encodings from local js-tiktoken without network calls", async () => {
    installOfflineTiktokenFetch();

    const cl100k = await getEncoding("cl100k_base");
    expect(cl100k.encode("hello openwiki").length).toBeGreaterThan(0);

    const gpt4o = await encodingForModel("gpt-4o");
    expect(gpt4o.encode("hello openwiki").length).toBeGreaterThan(0);
  });
});

