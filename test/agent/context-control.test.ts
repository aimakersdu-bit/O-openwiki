import { AIMessage, HumanMessage } from "@langchain/core/messages";
import { ChatOpenAI } from "@langchain/openai";
import { ChatOpenRouter } from "@langchain/openrouter";
import { describe, expect, test } from "vitest";
import {
  createOpenWikiSummarizationMiddleware,
  resolveSummarizationPolicy,
} from "../../src/agent/context-control.ts";

describe("resolveSummarizationPolicy", () => {
  test("uses bounded token defaults when model profile has no maxInputTokens (ChatOpenAI / OpenAI-compatible)", () => {
    const model = new ChatOpenAI({ apiKey: "test", model: "z-ai/glm-5.2" });
    expect(resolveSummarizationPolicy(model, {})).toEqual({
      triggerTokens: 75_000,
      keepTokens: 15_000,
      truncateTriggerTokens: 52_500,
    });
  });

  test("uses bounded token defaults for ChatOpenRouter models missing from static profiles", () => {
    const model = new ChatOpenRouter({
      apiKey: "test",
      model: "z-ai/glm-5.2",
    });
    expect(resolveSummarizationPolicy(model, {})).toEqual({
      triggerTokens: 75_000,
      keepTokens: 15_000,
      truncateTriggerTokens: 52_500,
    });
  });

  test("caps high-profile models so summarization triggers before 174k drag", () => {
    const model = new ChatOpenRouter({
      apiKey: "test",
      model: "z-ai/glm-4.7",
    });
    expect(resolveSummarizationPolicy(model, {})).toEqual({
      triggerTokens: 96_000,
      keepTokens: 16_000,
      truncateTriggerTokens: 67_200,
    });
  });

  test("derives trigger and keep from OPENWIKI_CONTEXT_MAX_TOKENS", () => {
    const model = new ChatOpenAI({ apiKey: "test", model: "glm-5.2" });
    expect(
      resolveSummarizationPolicy(model, {
        OPENWIKI_CONTEXT_MAX_TOKENS: "128000",
      }),
    ).toEqual({
      triggerTokens: 83_200,
      keepTokens: 15_360,
      truncateTriggerTokens: 58_240,
    });
  });

  test("honors explicit trigger/keep overrides and clamps keep below trigger", () => {
    const model = new ChatOpenAI({ apiKey: "test", model: "glm-5.2" });
    expect(
      resolveSummarizationPolicy(model, {
        OPENWIKI_SUMMARY_TRIGGER_TOKENS: "10000",
        OPENWIKI_SUMMARY_KEEP_TOKENS: "9000",
      }),
    ).toEqual({
      triggerTokens: 10_000,
      keepTokens: 4_000,
      truncateTriggerTokens: 7_000,
    });
  });
});

describe("createOpenWikiSummarizationMiddleware", () => {
  test("triggers summarization at configured token threshold regardless of missing model profile", async () => {
    const writes: string[] = [];
    const recordingBackend = {
      write: async (filePath: string) => {
        writes.push(filePath);
        return { path: filePath };
      },
      downloadFiles: async () => [],
    };
    const fakeModel = {
      profile: {},
      invoke: async () => new AIMessage("condensed summary"),
    };

    const { middleware, policy } = createOpenWikiSummarizationMiddleware(
      recordingBackend as never,
      fakeModel as never,
      {
        OPENWIKI_SUMMARY_TRIGGER_TOKENS: "400",
        OPENWIKI_SUMMARY_KEEP_TOKENS: "100",
      },
    );

    expect(middleware.name).toBe("SummarizationMiddleware");
    expect(policy.triggerTokens).toBe(400);

    const longBlock = "x".repeat(1200);
    const messages = [
      new HumanMessage(longBlock),
      new AIMessage(longBlock),
      new HumanMessage("latest question"),
    ];
    let seenMessages: unknown[] = [];

    await (
      middleware as unknown as {
        wrapModelCall: (
          request: unknown,
          handler: (request: { messages: unknown[] }) => Promise<unknown>,
        ) => Promise<unknown>;
      }
    ).wrapModelCall(
      { messages, state: {}, systemMessage: undefined, tools: [] },
      async (req) => {
        seenMessages = req.messages;
        return { result: [] };
      },
    );

    expect(writes).toHaveLength(1);
    expect(writes[0]).toMatch(/^\/conversation_history\/session_/u);
    expect(seenMessages.length).toBeLessThan(messages.length);
  });
});

