import type { BaseChatModel } from "@langchain/core/language_models/chat_models";
import {
  createSummarizationMiddleware,
  type AnyBackendProtocol,
} from "deepagents";
import {
  DEFAULT_SUMMARY_KEEP_TOKENS,
  DEFAULT_SUMMARY_TRIGGER_TOKENS,
  resolveContextMaxTokens,
  resolveSummaryKeepTokens,
  resolveSummaryTriggerTokens,
} from "../config/constants.js";

const PROFILE_TRIGGER_CAP_TOKENS = 96_000;
const PROFILE_KEEP_CAP_TOKENS = 16_000;
const MIN_TRIGGER_TOKENS = 200;
const MIN_KEEP_TOKENS = 50;

export type ResolvedSummarizationPolicy = {
  triggerTokens: number;
  keepTokens: number;
  truncateTriggerTokens: number;
};

function readModelMaxInputTokens(model: BaseChatModel): number | undefined {
  const profile = (model as { profile?: { maxInputTokens?: unknown } }).profile;
  const maxInputTokens = profile?.maxInputTokens;
  if (
    typeof maxInputTokens === "number" &&
    Number.isFinite(maxInputTokens) &&
    maxInputTokens > 0
  ) {
    return maxInputTokens;
  }
  return undefined;
}

/**
 * Resolves deterministic token budgets for DeepAgents' summarization middleware.
 *
 * Unlike deepagents' built-in computeSummarizationDefaults() — which falls back
 * to 170k tokens whenever `model.profile.maxInputTokens` is absent (always true
 * for ChatOpenAI on openai-compatible proxies and unprofiled OpenRouter models) —
 * this policy enforces bounded token triggers across every provider.
 */
export function resolveSummarizationPolicy(
  model: BaseChatModel,
  env: NodeJS.ProcessEnv = process.env,
): ResolvedSummarizationPolicy {
  const explicitTrigger = resolveSummaryTriggerTokens(env);
  const explicitKeep = resolveSummaryKeepTokens(env);
  const explicitMax = resolveContextMaxTokens(env);
  const profileMax = readModelMaxInputTokens(model);

  let triggerTokens: number;
  if (explicitTrigger !== undefined) {
    triggerTokens = Math.max(MIN_TRIGGER_TOKENS, explicitTrigger);
  } else if (explicitMax !== undefined) {
    triggerTokens = Math.max(4_000, Math.floor(explicitMax * 0.65));
  } else if (profileMax !== undefined) {
    triggerTokens = Math.min(
      Math.floor(profileMax * 0.75),
      PROFILE_TRIGGER_CAP_TOKENS,
    );
  } else {
    triggerTokens = DEFAULT_SUMMARY_TRIGGER_TOKENS;
  }

  let rawKeepTokens: number;
  if (explicitKeep !== undefined) {
    rawKeepTokens = explicitKeep;
  } else if (explicitMax !== undefined) {
    rawKeepTokens = Math.floor(explicitMax * 0.12);
  } else if (profileMax !== undefined) {
    rawKeepTokens = Math.min(
      Math.floor(profileMax * 0.1),
      PROFILE_KEEP_CAP_TOKENS,
    );
  } else {
    rawKeepTokens = DEFAULT_SUMMARY_KEEP_TOKENS;
  }

  const maxAllowedKeep = Math.max(
    MIN_KEEP_TOKENS,
    Math.floor(triggerTokens * 0.4),
  );
  const keepTokens = Math.max(
    MIN_KEEP_TOKENS,
    Math.min(rawKeepTokens, maxAllowedKeep),
  );
  const truncateTriggerTokens = Math.max(
    keepTokens + 1,
    Math.round(triggerTokens * 0.7),
  );

  return {
    triggerTokens,
    keepTokens,
    truncateTriggerTokens,
  };
}

/**
 * Builds a custom `SummarizationMiddleware` instance whose `name` matches
 * deepagents' built-in `"SummarizationMiddleware"`, allowing `mergeMiddlewareStack`
 * to replace the default fallback thresholds on both main and subagent graphs.
 */
export function createOpenWikiSummarizationMiddleware(
  backend: AnyBackendProtocol,
  model: BaseChatModel,
  env: NodeJS.ProcessEnv = process.env,
) {
  const policy = resolveSummarizationPolicy(model, env);
  const middleware = createSummarizationMiddleware({
    backend,
    model,
    trigger: { type: "tokens", value: policy.triggerTokens },
    keep: { type: "tokens", value: policy.keepTokens },
    truncateArgsSettings: {
      trigger: { type: "tokens", value: policy.truncateTriggerTokens },
      keep: { type: "tokens", value: policy.keepTokens },
      maxLength: 2_000,
    },
  });

  return { middleware, policy };
}
